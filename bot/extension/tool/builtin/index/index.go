package index

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/semaphore"

	indexcore "nekocode/bot/extension/tool/builtin/index/core"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/workspace"
)

// IndexTool exposes the code graph to the agent via the tool system.
// It lazily initializes its own Manager on first use, so registration
// requires no external setup.
type IndexTool struct {
	once       sync.Once
	operations *semaphore.Weighted
	lifetime   context.Context
	stop       context.CancelFunc
	root       string
	closed     bool
	mgr        *indexcore.Manager
	mgrErr     error
}

// NewIndexTool creates a new index tool. The Manager is built lazily on
// first Execute using the injected workspace, or cwd for standalone use.
func NewIndexTool() *IndexTool {
	return &IndexTool{}
}

func (t *IndexTool) setup() {
	t.once.Do(func() {
		t.operations = semaphore.NewWeighted(math.MaxInt64)
		t.lifetime, t.stop = context.WithCancel(context.Background())
	})
}

// Normal queries share a ready manager. The first query and maintenance own
// it exclusively. Both waiting for admission and opening the graph respect
// the caller's deadline and the lifetime of the tool.
func (t *IndexTool) operation(ctx context.Context, exclusive bool) (context.Context, func(), error) {
	t.setup()
	if t.lifetime.Err() != nil {
		return nil, nil, fmt.Errorf("index tool is closed")
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(t.lifetime, cancel)
	finish := func() { stop(); cancel() }
	weight := int64(1)
	if exclusive {
		weight = math.MaxInt64
	}
	if err := t.operations.Acquire(ctx, weight); err != nil {
		finish()
		return nil, nil, err
	}
	if !exclusive && t.mgr == nil {
		t.operations.Release(weight)
		weight = math.MaxInt64
		if err := t.operations.Acquire(ctx, weight); err != nil {
			finish()
			return nil, nil, err
		}
	}
	return ctx, func() { t.operations.Release(weight); finish() }, nil
}

func (t *IndexTool) ensureInit(ctx context.Context) (*indexcore.Manager, error) {
	cwd, err := workspace.WorkingDirectory(ctx)
	if err != nil {
		return nil, err
	}
	if err := workspace.CheckPrivateRead(ctx, cwd); err != nil {
		return nil, err
	}
	if t.closed {
		return nil, fmt.Errorf("index tool is closed")
	}
	if t.root != "" && t.root != cwd {
		return nil, fmt.Errorf("index tool belongs to workspace %q, not %q", t.root, cwd)
	}
	if t.root == "" {
		t.root = cwd
	}
	if t.mgr == nil {
		manager, err := indexcore.NewManager(cwd)
		if err != nil {
			return nil, err
		}
		if err := manager.InitContext(ctx); err != nil {
			if closeErr := manager.Close(); closeErr != nil {
				t.mgr, t.mgrErr = manager, errors.Join(err, closeErr)
				return nil, t.mgrErr
			}
			return nil, err
		}
		t.mgr, t.mgrErr = manager, nil
	}
	return t.mgr, t.mgrErr
}

// Close releases the index watcher and database owned by this tool instance.
func (t *IndexTool) Close() error {
	t.setup()
	t.stop()
	_ = t.operations.Acquire(context.Background(), math.MaxInt64)
	defer t.operations.Release(math.MaxInt64)
	if t.closed {
		return nil
	}
	t.closed = true
	if t.mgr != nil {
		return t.mgr.Close()
	}
	return nil
}

func (t *IndexTool) Name() string { return "index" }
func (t *IndexTool) ExecutionMode(args map[string]any) core.ExecutionMode {
	return core.ModeParallel
}

func (t *IndexTool) Description() string {
	return "Query the project index for symbols (symbol:), callers/callees, files (file:), package dependencies (deps:), symbol names/signatures/docs (search:), or an architecture overview (skeleton). Use it when code structure is the question; confirm relevant source before editing because index results are navigation evidence, not current file contents. Call relations use name matching; verify important relationships with LSP or source. Use grep/read if the index is unavailable."
}

func (t *IndexTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{
			Name:        "query",
			Type:        "string",
			Description: "Format: symbol:<name>, callers:<name>, callees:<name>, deps:<pkg>, file:<name>, search:<term>, or skeleton",
			Required:    true,
		},
	}
}

func (t *IndexTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	query, _ := args["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" {
		return core.ToolOutput{}, fmt.Errorf("missing required parameter 'query'; use symbol:<name>, callers:<name>, callees:<name>, deps:<pkg>, file:<name>, search:<term>, or skeleton")
	}
	prefix, value := "skeleton", ""
	if query != "skeleton" {
		var ok bool
		prefix, value, ok = strings.Cut(query, ":")
		if !ok {
			return core.ToolOutput{}, fmt.Errorf("invalid index query format; use <prefix>:<value> or skeleton")
		}
		switch prefix {
		case "symbol", "callers", "callees", "deps", "file", "search":
		default:
			return core.ToolOutput{}, fmt.Errorf("unknown index query prefix %q; use symbol, callers, callees, deps, file, search, or skeleton", prefix)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return core.ToolOutput{}, fmt.Errorf("index query %q requires a nonempty value", prefix)
		}
	}
	ctx, finish, err := t.operation(ctx, false)
	if err != nil {
		return core.ToolOutput{}, err
	}
	defer finish()
	mgr, err := t.ensureInit(ctx)
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("index initialization failed: %w; use grep/read for this task", err)
	}
	if !mgr.Available() {
		return core.ToolOutput{}, fmt.Errorf("project index unavailable: no supported project marker found; use glob/grep/read for this task")
	}
	switch prefix {
	case "skeleton":
		return core.ToolOutput{Text: mgr.Skeleton()}, nil
	case "symbol":
		return core.ToolOutput{Text: querySymbol(mgr, value)}, nil
	case "callers":
		return core.ToolOutput{Text: queryCalls(mgr, value, true)}, nil
	case "callees":
		return core.ToolOutput{Text: queryCalls(mgr, value, false)}, nil
	case "deps":
		return core.ToolOutput{Text: queryDeps(mgr, value)}, nil
	case "file":
		return core.ToolOutput{Text: queryFile(mgr, value)}, nil
	default:
		text, err := querySearch(mgr, value)
		return core.ToolOutput{Text: text}, err
	}
}

func querySymbol(mgr *indexcore.Manager, name string) string {
	symbols := mgr.QuerySymbol(name)
	if len(symbols) == 0 {
		return fmt.Sprintf("No symbols matching '%s' found in project index. Try grep for a broader search.", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d symbol(s) matching '%s':\n", len(symbols), name)
	for _, s := range symbols {
		fmt.Fprintf(&b, "  %s %s — %s:%d (%s)\n", s.Kind, s.Name, mgr.DisplayPath(s.File), s.Line, s.PkgPath)
	}
	return b.String()
}

func queryCalls(mgr *indexcore.Manager, name string, callers bool) string {
	direction := "callee"
	relations := mgr.QueryCallees(name)
	if callers {
		direction = "caller"
		relations = mgr.QueryCallers(name)
	}
	if len(relations) == 0 {
		return fmt.Sprintf("No resolved %ss found for symbols matching '%s'.", direction, name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d resolved %s relation(s) for symbols matching '%s':\n", len(relations), direction, name)
	for _, relation := range relations {
		if callers {
			writeCallRelation(&b, mgr, relation.Related, relation.Symbol)
		} else {
			writeCallRelation(&b, mgr, relation.Symbol, relation.Related)
		}
	}
	return b.String()
}

func writeCallRelation(b *strings.Builder, mgr *indexcore.Manager, caller, callee indexcore.Symbol) {
	fmt.Fprintf(b, "  %s %s — %s:%d -> %s %s — %s:%d\n",
		caller.Kind, caller.Name, mgr.DisplayPath(caller.File), caller.Line,
		callee.Kind, callee.Name, mgr.DisplayPath(callee.File), callee.Line)
}

func queryDeps(mgr *indexcore.Manager, pkgPath string) string {
	deps := mgr.QueryDeps(pkgPath)
	if deps == nil {
		return fmt.Sprintf("Package '%s' not found in project index or has no internal dependencies.", pkgPath)
	}
	sort.Strings(deps)
	var b strings.Builder
	fmt.Fprintf(&b, "Dependencies of %s (%d):\n", pkgPath, len(deps))
	for _, d := range deps {
		fmt.Fprintf(&b, "  %s\n", d)
	}
	return b.String()
}

func queryFile(mgr *indexcore.Manager, name string) string {
	files := mgr.QueryFile(name)
	if len(files) == 0 {
		return fmt.Sprintf("No files matching '%s' found in project index. The file may have been deleted or renamed — try glob to search the filesystem directly.", name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d file(s) matching '%s':\n", len(files), name)
	for _, f := range files {
		fmt.Fprintf(&b, "  %s\n", mgr.DisplayPath(f.Path))
	}
	return b.String()
}

func querySearch(mgr *indexcore.Manager, term string) (string, error) {
	nodes, err := mgr.Search(term, 50)
	if err != nil {
		return "", fmt.Errorf("index search failed: %w; use grep/read for this task", err)
	}
	if nodes == nil {
		return "", fmt.Errorf("index search unavailable; use grep/read for this task")
	}
	if len(nodes) == 0 {
		return fmt.Sprintf("No results for '%s' in project index.", term), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d result(s) for '%s':\n", len(nodes), term)
	for _, n := range nodes {
		fmt.Fprintf(&b, "  %s %s — %s", n.Kind, n.Name, mgr.DisplayPath(n.File))
		if n.Line > 0 {
			fmt.Fprintf(&b, ":%d", n.Line)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
