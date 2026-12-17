package session

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

const listProjectionVersion = 5

// The list is disposable. A cache hit also needs the matching manifest revision
// and display name because a rename preserves the history revision.
type listProjection struct {
	Version    int    `json:"version"`
	Revision   string `json:"revision"`
	SourceSize int64  `json:"source_size"`
	SourceTime int64  `json:"source_time"`
	Meta       Meta   `json:"meta"`
}

func loadMeta(id string) (Meta, error) { return loadMetaAt(dir(), id) }

func loadMetaAt(root, id string) (Meta, error) {
	path := filepath.Join(root, id, "session.json")
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return Meta{}, err
	}
	defer cleanup.Close(file)
	info, err := file.Stat()
	if err != nil {
		return Meta{}, err
	}
	cachePath := filepath.Join(root, id, "list-meta.json")
	var cached listProjection
	data, err := readSessionFile(nil, cachePath)
	validCache := err == nil && json.Unmarshal(data, &cached) == nil
	if validCache && info.Mode().Perm() == 0600 &&
		cached.Version == listProjectionVersion && cached.SourceSize == info.Size() && cached.SourceTime == info.ModTime().UnixNano() &&
		cached.Meta.ID == id && cached.Meta.MsgCount >= 0 && projectionMatchesManifest(file, cached.Revision, cached.Meta.Name) {
		return cached.Meta, nil
	}
	data, err = io.ReadAll(file)
	if err != nil {
		return Meta{}, err
	}
	stored, err := decodeManifest(data, id)
	if err != nil {
		return Meta{}, err
	}
	meta := Meta{ID: id, Name: stored.Name, CWD: stored.CWD, CreatedAt: stored.CreatedAt, UpdatedAt: stored.UpdatedAt,
		MsgCount: max(stored.Messages.Count, stored.TranscriptSeq), ForkedFrom: stored.ForkedFrom}

	if info.Mode().Perm() != 0600 {
		_ = file.Chmod(0600)
	}
	projection := listProjection{Version: listProjectionVersion, Revision: stored.Revision, SourceSize: info.Size(), SourceTime: info.ModTime().UnixNano(), Meta: meta}
	// Older manifest layouts may require decoding on every list. Avoid
	// republishing identical metadata when the cached fields already match.
	if validCache && cached == projection {
		return meta, nil
	}
	if data, err := json.Marshal(projection); err == nil {
		// Read-only archives and full disks still allow listing via the manifest.
		_ = writeListProjection(cachePath, data)
	}
	return meta, nil
}

// Read the identity from the same manifest being listed. Backup restoration
// can replace it without changing the recovery fence or the file timestamps.
// Unrecognized layouts (including older v4 snapshots) use the full decoder.
func projectionMatchesManifest(file *os.File, revision, name string) bool {
	if revision == "" {
		return false
	}
	// ReadAt leaves the fallback reader at offset zero. Limit speculative
	// decoding even when an older or reformatted file begins with a large field.
	decoder := json.NewDecoder(io.NewSectionReader(file, 0, 4096))
	for _, want := range []any{json.Delim('{'), "revision", revision, "name", name} {
		token, err := decoder.Token()
		if err != nil || token != want {
			return false
		}
	}
	return true
}

func writeListProjection(path string, data []byte) error {
	// Cache writes may race deletion. Never create the parent directory here:
	// a list reader must not recreate a deleted session or its fork source.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".list-meta-*.tmp")
	if err != nil {
		return err
	}
	defer cleanup.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// This cache is disposable, so durability fsyncs would only add latency.
	// Rename publishes complete JSON; incomplete cache data is never exposed.
	return os.Rename(tmp.Name(), path)
}
