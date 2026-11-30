package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nekocode/util/filelock"
	"nekocode/util/fs"
)

// currentVersion bounds memory even for large files and distinguishes absence
// from a regular file with empty contents.
func currentVersion(path string) (fileVersion, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileVersion{}, nil
	}
	if err != nil {
		return fileVersion{}, err
	}
	if !info.Mode().IsRegular() {
		return fileVersion{}, fmt.Errorf("checkpoint: unsupported non-file target %s", path)
	}
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return fileVersion{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return fileVersion{}, err
	}
	if !os.SameFile(info, opened) {
		return fileVersion{}, fmt.Errorf("checkpoint: file changed while opening %s", path)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return fileVersion{}, err
	}
	return fileVersion{Digest: hex.EncodeToString(digest.Sum(nil)), Mode: uint32(opened.Mode().Perm())}, nil
}

// An absent parent has no object ID of its own. Capture the closest existing
// directory so a different checkout at the same pathname cannot inherit it.
func parentIdentity(parent string) (string, directoryAnchor, error) {
	for dir := parent; ; dir = filepath.Dir(dir) {
		object, err := filelock.ObjectID(dir)
		if err != nil {
			return "", directoryAnchor{}, err
		}
		if object != "" {
			if dir == parent {
				return object, directoryAnchor{}, nil
			}
			return "", directoryAnchor{Path: dir, Object: object}, nil
		}
		if dir == filepath.Dir(dir) {
			return "", directoryAnchor{}, fmt.Errorf("checkpoint: no surviving ancestor for %s", parent)
		}
	}
}

// Keep directory metadata in flight. Finalize persists only the directories
// the operation actually removed.
func snapshotParentDirectories(parent string) ([]removedDirectory, error) {
	var dirs []removedDirectory
	for dir := parent; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		object, err := filelock.ObjectID(dir)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, removedDirectory{directoryAnchor{dir, object}, uint32(info.Mode() & directoryModeBits)})
		if dir == filepath.Dir(dir) {
			return dirs, nil
		}
	}
}

// An object on either side distinguishes a recorded directory transition
// from a legacy manifest that stored neither identity.
func (e entry) parentRecorded() bool {
	return e.BeforeParentObject != "" || e.ParentObject != "" || e.Ancestor.Object != ""
}

func (e entry) parentRemoved() bool {
	return e.ParentObject == "" && (e.BeforeParentObject != "" || e.Ancestor.Object != "")
}

// Capture paths normally have canonical parents. Git and callers of Manager
// may supply a parent alias, so retain its original destination as well.
func (e entry) sameParent(restoredObject string) (bool, error) {
	parent := filepath.Dir(e.Path)
	current, err := fs.CanonicalPath(parent)
	expected := e.Parent
	if expected == "" {
		// Old journals only attest the original pathname.
		expected = parent
	}
	if err != nil || current != expected || !e.parentRecorded() {
		return current == expected, err
	}
	if restoredObject != "" {
		// Recovery may find a directory published by this rewind. Verify
		// both it and the checkout in which it was originally published.
		if e.Ancestor.Object == "" {
			return false, fmt.Errorf("checkpoint: cannot verify the original directory for %s; review the interrupted rewind manually", e.Path)
		}
		object, err := filelock.ObjectID(e.Ancestor.Path)
		if err != nil || object != e.Ancestor.Object {
			return false, err
		}
		object, err = filelock.ObjectID(current)
		return object == restoredObject, err
	}
	object, ancestor, err := parentIdentity(current)
	return object == e.ParentObject && ancestor == e.Ancestor, err
}

func (m *Manager) changed(item entry) (bool, ChangeKind, fileVersion, error) {
	version, err := currentVersion(item.Path)
	if err != nil {
		return false, "", version, err
	}
	kind := ChangeModified
	if version.Digest == "" {
		if item.Before == "absent" {
			return false, "", version, nil
		}
		kind = ChangeDeleted
	} else if item.Before == "absent" {
		kind = ChangeCreated
	}
	if item.Before == "file" {
		info, err := os.Lstat(filepath.Join(m.activeDir(), item.Snapshot))
		if err != nil {
			return false, "", version, err
		}
		if !info.Mode().IsRegular() {
			return false, "", version, fmt.Errorf("checkpoint: invalid snapshot for %s", item.Path)
		}
	}
	return version != item.beforeVersion(), kind, version, nil
}

type fileState struct {
	exists bool
	data   []byte
	mode   os.FileMode
}

func (s fileState) version() fileVersion {
	if !s.exists {
		return fileVersion{}
	}
	return fileVersion{Digest: contentDigest(s.data), Mode: uint32(s.mode.Perm())}
}

func (e entry) beforeVersion() fileVersion {
	return fileVersion{Digest: e.Digest, Mode: e.Mode}
}

func readFileState(path string) (fileState, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileState{}, nil
	}
	if err != nil {
		return fileState{}, fmt.Errorf("checkpoint: inspect current file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fileState{}, fmt.Errorf("checkpoint: unsupported non-file target %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileState{}, fmt.Errorf("checkpoint: read current file %s: %w", path, err)
	}
	return fileState{exists: true, data: data, mode: info.Mode().Perm()}, nil
}

func readAuthenticatedFile(path, digest string) ([]byte, error) {
	data, err := readStableRegularFile(path)
	if err != nil {
		return nil, err
	}
	if contentDigest(data) != digest {
		return nil, fmt.Errorf("content digest mismatch")
	}
	return data, nil
}

func readStableRegularFile(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return nil, fmt.Errorf("file changed while opening")
	}
	return io.ReadAll(file)
}

func contentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func applyFileState(path string, state fileState) error {
	if !state.exists {
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		return syncPath(filepath.Dir(path))
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".nekocode-rewind-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err = tmp.Write(state.data); err == nil {
		err = tmp.Chmod(state.mode.Perm())
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err == nil {
		err = syncPath(parent)
	}
	return err
}

func secureDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func writePrivateFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func syncPath(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	return errors.Join(syncErr, file.Close())
}
