package lspcore

import (
	"context"
	"fmt"
	"nekocode/bot/extension/tool/runtime/workspace"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// ServerSpec declares how to launch one language server. Command resolves on
// PATH (the binary is never bundled); InstallHint is surfaced when it is missing.
// Extensions are the file suffixes (".go", ".rs") this server handles — they
// drive file → language routing, so a config-only entry can add a new language
// without any code change.
type ServerSpec struct {
	Command     string
	Args        []string
	Env         map[string]string
	LanguageID  string
	Extensions  []string
	InstallHint string
}

// Manager owns the lazily-spawned language servers for a session. Servers start
// on first query for their language and are reused; the session-scoped context
// (cancelled by Close) bounds their lifetime, not a single turn.
type Manager struct {
	root     context.Context
	cancel   context.CancelFunc
	wsRoot   string
	specs    map[string]ServerSpec
	extIndex map[string]string // file extension → language key, derived from specs

	mu       sync.Mutex
	clients  map[string]*client
	starting map[string]*clientStartup
	closed   bool
	startups sync.WaitGroup
}

type clientStartup struct {
	done   chan struct{}
	client *client
	err    error
}

// NewManager creates a manager rooted at wsRoot. Specs may be built with
// DefaultSpecs and overridden per language.
func NewManager(wsRoot string, specs map[string]ServerSpec) *Manager {
	root, cancel := context.WithCancel(context.Background())
	extIndex := map[string]string{}
	for lang, spec := range specs {
		for _, ext := range spec.Extensions {
			extIndex[strings.ToLower(ext)] = lang
		}
	}
	return &Manager{
		root:     root,
		cancel:   cancel,
		wsRoot:   wsRoot,
		specs:    specs,
		extIndex: extIndex,
		clients:  map[string]*client{},
		starting: map[string]*clientStartup{},
	}
}

// Close shuts down every spawned language server and cancels the manager's
// session context. Idempotent.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	cs := make([]*client, 0, len(m.clients))
	for _, c := range m.clients {
		cs = append(cs, c)
	}
	m.clients = map[string]*client{}
	m.mu.Unlock()
	for _, c := range cs {
		c.close()
	}
	m.cancel()
	m.startups.Wait()
}

// DefaultSpecs maps a language key to its conventional server. Commands are
// tried on PATH; nothing here ships with nekocode. Extensions drive file
// routing, so a caller can override any entry or add a new language entirely.
func DefaultSpecs() map[string]ServerSpec {
	return map[string]ServerSpec{
		"go":         {Command: "gopls", LanguageID: "go", Extensions: []string{".go"}, InstallHint: "go install golang.org/x/tools/gopls@latest"},
		"rust":       {Command: "rust-analyzer", LanguageID: "rust", Extensions: []string{".rs"}, InstallHint: "rustup component add rust-analyzer"},
		"typescript": {Command: "typescript-language-server", Args: []string{"--stdio"}, LanguageID: "typescript", Extensions: []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}, InstallHint: "npm i -g typescript-language-server typescript"},
		"python":     {Command: "pyright-langserver", Args: []string{"--stdio"}, LanguageID: "python", Extensions: []string{".py", ".pyi"}, InstallHint: "npm i -g pyright"},
		"cpp":        {Command: "clangd", LanguageID: "cpp", Extensions: []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx"}, InstallHint: "install clangd (LLVM): apt install clangd / brew install llvm / scoop install llvm"},
		"csharp":     {Command: "csharp-ls", LanguageID: "csharp", Extensions: []string{".cs"}, InstallHint: "dotnet tool install --global csharp-ls"},
		"java":       {Command: "jdtls", LanguageID: "java", Extensions: []string{".java"}, InstallHint: "install eclipse.jdt.ls (jdtls): brew install jdtls / from the JDT-LS releases"},
		"ruby":       {Command: "ruby-lsp", LanguageID: "ruby", Extensions: []string{".rb"}, InstallHint: "gem install ruby-lsp"},
		"php":        {Command: "intelephense", Args: []string{"--stdio"}, LanguageID: "php", Extensions: []string{".php"}, InstallHint: "npm i -g intelephense"},
		"lua":        {Command: "lua-language-server", LanguageID: "lua", Extensions: []string{".lua"}, InstallHint: "install lua-language-server: brew install lua-language-server / scoop install lua-language-server"},
		"bash":       {Command: "bash-language-server", Args: []string{"start"}, LanguageID: "shellscript", Extensions: []string{".sh", ".bash"}, InstallHint: "npm i -g bash-language-server"},
		"zig":        {Command: "zls", LanguageID: "zig", Extensions: []string{".zig"}, InstallHint: "install zls (ziglang/zls) matching your zig version"},
		"kotlin":     {Command: "kotlin-language-server", LanguageID: "kotlin", Extensions: []string{".kt", ".kts"}, InstallHint: "install kotlin-language-server: brew install kotlin-language-server"},
		"swift":      {Command: "sourcekit-lsp", LanguageID: "swift", Extensions: []string{".swift"}, InstallHint: "ships with the Swift toolchain (swift.org/download)"},
		"haskell":    {Command: "haskell-language-server-wrapper", Args: []string{"--lsp"}, LanguageID: "haskell", Extensions: []string{".hs"}, InstallHint: "install via ghcup: ghcup install hls"},
	}
}

// notInstalledError carries the install hint so a tool can tell the model
// exactly how to make the capability available.
type notInstalledError struct {
	command string
	hint    string
}

func (e *notInstalledError) Error() string {
	return fmt.Sprintf("language server %q not found on PATH. Install it: %s", e.command, e.hint)
}

func (m *Manager) abs(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(m.wsRoot, p)
}

// resolve returns the running client for the file's language, spawning it on
// first use. Concurrent first-use calls (a parallel read-only tool batch) share
// one spawn via the starting gate instead of launching duplicate servers.
func (m *Manager) resolve(ctx context.Context, path string) (*client, error) {
	lang := m.extIndex[strings.ToLower(filepath.Ext(path))]
	if lang == "" {
		return nil, fmt.Errorf("no language server configured for %s", filepath.Ext(path))
	}
	spec, ok := m.specs[lang]
	if !ok || spec.Command == "" {
		return nil, fmt.Errorf("no language server configured for %s files", lang)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	var disconnected *client
	if c := m.clients[lang]; c != nil {
		select {
		case <-c.conn.closed:
			delete(m.clients, lang)
			disconnected = c
		default:
			m.mu.Unlock()
			return c, nil
		}
	}
	start := m.starting[lang]
	if start == nil {
		start = &clientStartup{done: make(chan struct{})}
		m.starting[lang] = start
		m.startups.Add(1)
		go m.start(lang, spec, start, disconnected)
	}
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.root.Done():
		return nil, m.root.Err()
	case <-start.done:
		return start.client, start.err
	}
}

func (m *Manager) start(lang string, spec ServerSpec, start *clientStartup, disconnected *client) {
	defer m.startups.Done()
	if disconnected != nil {
		// The read loop has ended. Reap the old process before opening a fresh
		// connection with its own document versions and diagnostic cache.
		disconnected.terminate()
	}
	c, err := m.spawn(spec)
	m.mu.Lock()
	delete(m.starting, lang)
	if m.closed {
		start.err = context.Canceled
	} else {
		start.client, start.err = c, err
		if err == nil {
			m.clients[lang] = c
		}
	}
	close(start.done)
	m.mu.Unlock()
	if c != nil && start.client == nil {
		c.close()
	}
}

func (m *Manager) spawn(spec ServerSpec) (*client, error) {
	bin, err := exec.LookPath(spec.Command)
	if err != nil {
		return nil, &notInstalledError{command: spec.Command, hint: spec.InstallHint}
	}
	return startClient(m.root, bin, spec.Args, spec.Env, spec.LanguageID, m.wsRoot)
}

func (m *Manager) prepare(ctx context.Context, file string, line int, symbol string, occurrence ...int) (*client, string, Position, error) {
	path := m.abs(file)
	c, err := m.resolve(ctx, path)
	if err != nil {
		return nil, "", Position{}, err
	}
	uri := pathToURI(path)
	content, _, err := c.ensureSynced(uri, path)
	if err != nil {
		return nil, "", Position{}, err
	}
	pos, err := locate(string(content), line, symbol, c.posEnc, occurrence...)
	if err != nil {
		return nil, "", Position{}, err
	}
	return c, uri, pos, nil
}

// Definition resolves where a symbol on the given line is defined.
func (m *Manager) Definition(ctx context.Context, file string, line int, symbol string, occurrence ...int) (string, error) {
	c, uri, pos, err := m.prepare(ctx, file, line, symbol, occurrence...)
	if err != nil {
		return "", err
	}
	raw, err := c.query(ctx, "textDocument/definition", uri, pos)
	if err != nil {
		return indexingOr(err)
	}
	return m.formatLocations(ctx, "definition", parseLocations(raw)), nil
}

// indexingOr turns a persistent ContentModified into a retry-shortly message
// the model can act on, leaving any other error to surface.
func indexingOr(err error) (string, error) {
	if isContentModified(err) {
		return "the language server is still indexing this workspace — run the query again in a few seconds", nil
	}
	return "", err
}

// References lists every reference to a symbol across the workspace. It waits
// for a freshly started server's background index to settle so cross-file call
// sites are not missed (see client.referencesSettled).
func (m *Manager) References(ctx context.Context, file string, line int, symbol string, occurrence ...int) (string, error) {
	c, uri, pos, err := m.prepare(ctx, file, line, symbol, occurrence...)
	if err != nil {
		return "", err
	}
	locs, err := c.referencesSettled(ctx, uri, pos, m.abs(file))
	if err != nil {
		return indexingOr(err)
	}
	return m.formatLocations(ctx, "reference", locs), nil
}

// Hover returns the type signature and documentation for a symbol.
func (m *Manager) Hover(ctx context.Context, file string, line int, symbol string, occurrence ...int) (string, error) {
	c, uri, pos, err := m.prepare(ctx, file, line, symbol, occurrence...)
	if err != nil {
		return "", err
	}
	raw, err := c.query(ctx, "textDocument/hover", uri, pos)
	if err != nil {
		return indexingOr(err)
	}
	h := parseHover(raw)
	if h == "" {
		return "no hover information", nil
	}
	return h, nil
}

// Diagnostics reports compiler/linter problems for a file, waiting briefly for
// the server to publish a fresh set after didOpen/didChange.
func (m *Manager) Diagnostics(ctx context.Context, file string) (string, error) {
	path := m.abs(file)
	c, err := m.resolve(ctx, path)
	if err != nil {
		return "", err
	}
	uri := pathToURI(path)
	content, version, err := c.ensureSynced(uri, path)
	if err != nil {
		return "", err
	}
	result, err := c.waitDiagnostics(ctx, uri, version, 3*time.Second)
	if err != nil {
		return "", err
	}
	if !result.versioned {
		notice := "The language server did not provide a source version; diagnostic freshness is unverified. This does not confirm the current file is clean."
		if len(result.items) == 0 {
			return notice + "\nThe server reported no diagnostics for " + m.rel(path) + ".", nil
		}
		return notice + "\n" + formatDiagnostics(m.rel(path), content, result.items), nil
	}
	return formatDiagnostics(m.rel(path), content, result.items), nil
}

func (m *Manager) rel(path string) string {
	if r, err := filepath.Rel(m.wsRoot, path); err == nil && filepath.IsLocal(r) {
		return filepath.ToSlash(r)
	}
	return path
}

func (m *Manager) formatLocations(ctx context.Context, kind string, locs []Location) string {
	locs = slices.DeleteFunc(locs, func(l Location) bool {
		path := uriToPath(l.URI)
		return path == "" || workspace.CheckPrivateRead(ctx, path) != nil
	})
	if len(locs) == 0 {
		return "no " + kind + " found"
	}
	sort.Slice(locs, func(i, j int) bool {
		if locs[i].URI != locs[j].URI {
			return locs[i].URI < locs[j].URI
		}
		return locs[i].Range.Start.Line < locs[j].Range.Start.Line
	})
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s(s):\n", len(locs), kind)
	var lastPath string
	var lines sourceLines
	for _, l := range locs {
		p := uriToPath(l.URI)
		if p != lastPath {
			lines = readSourceLines(p)
			lastPath = p
		}
		line := l.Range.Start.Line + 1
		fmt.Fprintf(&b, "%s:%d", m.rel(p), line)
		if snippet := lines.snippet(l.Range.Start.Line); snippet != "" {
			fmt.Fprintf(&b, "  %s", snippet)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

type sourceLines []string

func readSourceLines(path string) sourceLines {
	content, err := readDocument(path)
	if err != nil {
		return nil
	}
	return documentLines(string(content))
}

func (lines sourceLines) snippet(line0 int) string {
	if line0 < 0 || line0 >= len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line0])
}
