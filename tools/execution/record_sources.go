package execution

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	utilfs "nekocode/internal/fs"
	"nekocode/internal/secrets"
	"nekocode/protocol"
	"nekocode/tools/workspace"
)

// A source version is a process-local observation. It cannot authorize edits.
type RecordSource struct {
	requested string
	path      string
	version   [32]byte
}

func (r *ReadEvidence) RecordSource(id, requested string) RecordSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[id]
	if !ok || entry.missing {
		return RecordSource{}
	}
	return RecordSource{requested, entry.path, entry.version}
}

type recordVersions struct {
	mu     sync.Mutex
	recent []recordVersion
}

type recordVersion struct {
	path    string
	sources []RecordSource
}

func (s *ExecutionState) TrackRecord(path string, sources []RecordSource) {
	// Compose reads are bounded. Keep first-seen order and recheck each
	// requested path, resolved path and version combination once.
	unique := make([]RecordSource, 0, len(sources))
	for _, source := range sources {
		if !slices.Contains(unique, source) {
			unique = append(unique, source)
		}
	}
	v := &s.records
	v.mu.Lock()
	defer v.mu.Unlock()
	v.recent = slices.DeleteFunc(v.recent, func(r recordVersion) bool { return r.path == path })
	if len(v.recent) == protocol.MaxRecordReferences {
		v.recent = v.recent[1:]
	}
	v.recent = append(v.recent, recordVersion{path, unique})
}

// RecordCheck shares a byte budget and file hashes within a single recheck.
type RecordCheck struct {
	Remaining int64
	CanRead   func(context.Context, string) bool
	versions  map[string][32]byte
}

// Check only paths captured by this executor, never paths supplied by a restored session.
func (s *ExecutionState) RecordStatus(ctx context.Context, ws *workspace.Manager, path string, check *RecordCheck) string {
	v := &s.records
	v.mu.Lock()
	var sources []RecordSource
	for _, record := range v.recent {
		if record.path == path {
			sources = record.sources
			break
		}
	}
	v.mu.Unlock()
	const unknown = "source versions unavailable"
	if len(sources) == 0 || ws == nil || check == nil || check.CanRead == nil {
		return unknown
	}
	if check.versions == nil {
		check.versions = make(map[string][32]byte)
	}
	status := ""
	changed := false
	for _, source := range sources {
		// Check the alias before resolving it and the destination before even
		// reusing a hash obtained through a different path.
		if source.path == "" || ctx.Err() != nil || !check.CanRead(ctx, source.requested) {
			status = unknown
			continue
		}
		resolved, root, allowed, err := ws.CheckRead(source.requested)
		if err != nil || !allowed || resolved != source.path || !check.CanRead(ctx, resolved) {
			status = unknown
			continue
		}
		version, ok := check.versions[resolved]
		if !ok {
			if check.Remaining <= 0 {
				status = unknown
				continue
			}
			base := root.Path
			if root.FileOnly {
				base = filepath.Dir(resolved)
			}
			rel, err := filepath.Rel(base, resolved)
			if err != nil {
				status = unknown
				continue
			}
			data, err := utilfs.ReadRegularFileInRoot(ctx, base, rel, check.Remaining)
			if err != nil {
				status = unknown
				continue
			}
			check.Remaining -= int64(len(data))
			version = sha256.Sum256(data)
			check.versions[resolved] = version
		}
		if version != source.version {
			changed = true
		}
	}
	if !changed {
		return status
	}
	const notice = "source content changed"
	if status != "" {
		return notice
	}
	seen := map[string]bool{}
	var inputs []string
	for _, source := range sources {
		if seen[source.path] {
			continue
		}
		if len(inputs) == 4 || len(source.requested) > 96 {
			return notice
		}
		seen[source.path] = true
		inputs = append(inputs, fmt.Sprintf("%q", secrets.Redact(source.requested)))
	}
	return notice + ". Original input files: " + strings.Join(inputs, ", ")
}
