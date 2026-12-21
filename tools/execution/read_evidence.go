package execution

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"sync"

	"github.com/google/uuid"
	"nekocode/internal/filelock"
	textutil "nekocode/internal/text"
)

const maxReadEvidence = 128

// Remember that a path was observed even after its detailed receipt expires.
// Once this bounded history fills, an unknown absent path needs one read too.
const maxObservedPaths = 4096

type readEvidence struct {
	path      string
	namespace string
	version   [32]byte
	preview   [32]byte
	sequence  uint64
	visible   bool
	missing   bool
}

// ReadEvidence tracks content knowledge from read and successful mutation results for one executor. It retains hashes, never file content,
// and is not copied with file caches or restored from session data.
type ReadEvidence struct {
	mu       sync.Mutex
	entries  map[string]readEvidence
	observed map[string]struct{}
	sequence uint64
}

// FileReadsFromContext enables version checks for managed tool execution.
// Raw standalone tools without ExecutionState retain their low-level API;
// applications use an Executor or supply their own isolated ExecutionState.
func FileReadsFromContext(ctx context.Context) *ReadEvidence {
	if state := ExecutionStateFromContext(ctx); state != nil {
		return &state.Reads
	}
	return nil
}

// Record creates a pending, process-local content-version receipt. Only delivery of its
// exact preview can activate it; producer/provider call IDs are not identities.
func (r *ReadEvidence) Record(path string, data []byte, preview string) string {
	if r == nil {
		return ""
	}
	return r.record(path, sha256.Sum256(data), false, preview)
}

// RecordMissing supplies an absence receipt when a write would require one.
func (r *ReadEvidence) RecordMissing(path, preview string) string {
	return r.record(path, [32]byte{}, true, preview)
}

// RecordMetadata remembers an existing file without granting content access.
// Seeing it again also retires any earlier receipt that it was absent.
func (r *ReadEvidence) RecordMetadata(path string) {
	if r == nil {
		return
	}
	path = normalizePath(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rememberPath(filelock.NamespaceKey(path))
}

// Caller holds r.mu. A new observation of existence retires even a delivered
// absence receipt before the new content preview reaches the model.
func (r *ReadEvidence) rememberPath(namespace string) {
	for id, entry := range r.entries {
		if entry.missing && entry.namespace == namespace {
			delete(r.entries, id)
		}
	}
	if len(r.observed) < maxObservedPaths {
		if r.observed == nil {
			r.observed = make(map[string]struct{})
		}
		r.observed[namespace] = struct{}{}
	}
}

func (r *ReadEvidence) record(path string, version [32]byte, missing bool, preview string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	path = normalizePath(path)
	namespace := filelock.NamespaceKey(path)
	if missing && !r.requiresAbsenceReceipt(namespace) {
		return ""
	}
	// An observed file cannot become a first-time creation just because the
	// read or write result was deferred, truncated, or evicted. Remembering
	// the path only restricts creation; Observe still grants version access.
	if !missing {
		r.rememberPath(namespace)
	}
	if r.entries == nil {
		r.entries = make(map[string]readEvidence)
	}
	if len(r.entries) >= maxReadEvidence {
		var oldest string
		for id, entry := range r.entries {
			if oldest == "" || entry.sequence < r.entries[oldest].sequence {
				oldest = id
			}
		}
		delete(r.entries, oldest)
	}
	r.sequence++
	id := uuid.NewString()
	r.entries[id] = readEvidence{path: path, namespace: namespace, version: version, missing: missing, preview: sha256.Sum256([]byte(textutil.NormalizeTerminalOutput(preview))), sequence: r.sequence}
	return id
}

// Observe replaces authorization with the reads actually present in one model
// request. Deferred/truncated results cannot activate the original preview.
func (r *ReadEvidence) Observe(deliveries map[string]string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	latest := make(map[string]readEvidence)
	for id, entry := range r.entries {
		content, present := deliveries[id]
		entry.visible = present && sha256.Sum256([]byte(content)) == entry.preview
		r.entries[id] = entry
		if entry.visible && entry.sequence > latest[entry.namespace].sequence {
			latest[entry.namespace] = entry
		}
	}
	if len(latest) == 0 {
		return
	}
	// Dropping a newer result from the next request must never reactivate
	// authorization for an older, different version.
	for id, entry := range r.entries {
		current := latest[entry.namespace]
		if entry.sequence < current.sequence && (entry.version != current.version || entry.missing != current.missing) {
			delete(r.entries, id)
		}
	}
}

// Check must run inside the same target lock as the following mutation.
func (r *ReadEvidence) Check(path string, data []byte) error {
	if r == nil {
		return nil
	}
	path = normalizePath(path)
	version := sha256.Sum256(data)
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.latestVisible(path); ok {
		if !entry.missing && entry.version == version {
			return nil
		}
		return fmt.Errorf("file changed since its delivered read: %s; read the current version before modifying it (check whether an earlier shell command modified it or whether your last read was truncated)", path)
	}
	return fmt.Errorf("no current read was delivered for %s (a previous read may have been truncated or dropped from context); read it in smaller startLine/endLine ranges before modifying it", path)
}

// HasCurrentRead reports whether path has a visible delivered read receipt
// whose recorded content hash still matches the current on-disk bytes.
func (r *ReadEvidence) HasCurrentRead(path string) bool {
	if r == nil || path == "" {
		return false
	}
	norm := normalizePath(path)
	r.mu.Lock()
	entry, ok := r.latestVisible(norm)
	r.mu.Unlock()
	if !ok || entry.missing {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return sha256.Sum256(data) == entry.version
}

// CheckMissing protects previously observed files from unintended recreation,
// including while the result of a read or creation is pending delivery.
func (r *ReadEvidence) CheckMissing(path string) error {
	if r == nil {
		return nil
	}
	path = normalizePath(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.latestVisible(path); ok && entry.missing {
		return nil
	}
	if _, seen := r.observed[filelock.NamespaceKey(path)]; seen {
		return fmt.Errorf("file removed since it was observed: %s; read the path again before recreating it", path)
	}
	if len(r.observed) >= maxObservedPaths {
		return fmt.Errorf("file observation history is full; read %s to confirm it is absent before creating it", path)
	}
	return nil
}

// Caller holds r.mu and supplies a normalized path.
func (r *ReadEvidence) requiresAbsenceReceipt(path string) bool {
	_, seen := r.observed[path]
	return seen || len(r.observed) >= maxObservedPaths
}

// Caller holds r.mu and supplies a normalized path.
func (r *ReadEvidence) latestVisible(path string) (readEvidence, bool) {
	var latest readEvidence
	for _, entry := range r.entries {
		if entry.visible && entry.path == path && entry.sequence > latest.sequence {
			latest = entry
		}
	}
	return latest, latest.visible
}

func (r *ReadEvidence) Invalidate(path string) {
	if r == nil {
		return
	}
	path = normalizePath(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.entries {
		if entry.path == path {
			delete(r.entries, id)
		}
	}
}

func (r *ReadEvidence) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.entries)
	clear(r.observed)
}

type batchVersionsKey struct{}

// BatchFileVersions tracks versions written by the current actor inside one
// tool-call batch so sequential edits to the same file can chain safely.
// It is discarded when the batch ends; cross-turn authorization still depends
// strictly on delivered receipts via ReadEvidence.Observe.
type BatchFileVersions struct {
	mu       sync.Mutex
	versions map[string][32]byte
}

func WithBatchFileVersions(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchVersionsKey{}, &BatchFileVersions{})
}

func batchFileVersionsFromContext(ctx context.Context) *BatchFileVersions {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(batchVersionsKey{}).(*BatchFileVersions)
	return b
}

func (b *BatchFileVersions) Record(path string, content []byte) {
	if b == nil {
		return
	}
	path = normalizePath(path)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.versions == nil {
		b.versions = make(map[string][32]byte)
	}
	b.versions[path] = sha256.Sum256(content)
}

func (b *BatchFileVersions) Invalidate(path string) {
	if b == nil {
		return
	}
	path = normalizePath(path)
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.versions, path)
}

func (b *BatchFileVersions) check(path string, data []byte) (found, matched bool) {
	if b == nil {
		return false, false
	}
	path = normalizePath(path)
	b.mu.Lock()
	want, ok := b.versions[path]
	b.mu.Unlock()
	if !ok {
		return false, false
	}
	return true, want == sha256.Sum256(data)
}

// CheckFileRead validates a mutation against the latest version produced in
// this batch when present, otherwise against the delivered ReadEvidence.
func CheckFileRead(ctx context.Context, path string, data []byte) error {
	reads := FileReadsFromContext(ctx)
	if reads == nil {
		return nil
	}
	if found, matched := batchFileVersionsFromContext(ctx).check(path, data); found {
		if matched {
			return nil
		}
		return fmt.Errorf("file changed since its previous edit in this batch: %s; read the current version before modifying it", normalizePath(path))
	}
	return reads.Check(path, data)
}
