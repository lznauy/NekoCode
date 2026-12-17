package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

// currentVersion bounds memory even for large files and distinguishes absence
// from a regular file with empty contents.
func currentVersion(path string) (fileVersion, error) {
	return streamVersion(path, nil)
}

// Hash the same bytes that are copied. Never hold a whole snapshot in memory.
func streamVersion(path string, dst io.Writer) (fileVersion, error) {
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
	defer cleanup.Close(file)
	opened, err := file.Stat()
	if err != nil {
		return fileVersion{}, err
	}
	if !os.SameFile(info, opened) {
		return fileVersion{}, fmt.Errorf("checkpoint: file changed while opening %s", path)
	}
	digest := sha256.New()
	if dst == nil {
		dst = digest
	} else {
		dst = io.MultiWriter(dst, digest)
	}
	// An extra byte detects a growing file, and bounds copying even if a
	// nonparticipating writer appends continuously.
	n, err := io.Copy(dst, io.LimitReader(file, opened.Size()+1))
	if err != nil {
		return fileVersion{}, err
	}
	// A replace can leave the open handle readable. Check the name again
	// after copying, including same-length edits and permission changes.
	after, err := os.Lstat(path)
	if err != nil {
		return fileVersion{}, err
	}
	if n != opened.Size() || !os.SameFile(opened, after) || opened.Size() != after.Size() ||
		opened.Mode() != after.Mode() || !opened.ModTime().Equal(after.ModTime()) {
		return fileVersion{}, fmt.Errorf("checkpoint: file changed while reading %s", path)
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

func (e entry) beforeVersion() fileVersion {
	return fileVersion{Digest: e.Digest, Mode: e.Mode}
}

// A new backup has no prior digest or workspace destination to validate.
func captureSnapshot(src, dst string) (fileVersion, error) {
	return copySnapshot(src, dst, fileVersion{Mode: 0600}, nil)
}

// Verify the staged bytes, then recheck the destination after the slow copy
// and sync, as close as possible to publication.
func copySnapshot(src, dst string, want fileVersion, check func() error) (fileVersion, error) {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".nekocode-rewind-*")
	if err != nil {
		return fileVersion{}, err
	}
	name := tmp.Name()
	version, err := streamVersion(src, tmp)
	if err == nil && want.Digest != "" && version.Digest != want.Digest {
		err = fmt.Errorf("content digest mismatch")
	}
	if err == nil && version.Digest != "" {
		if err = tmp.Chmod(os.FileMode(want.Mode).Perm()); err == nil {
			err = tmp.Sync()
		}
	}
	err = errors.Join(err, tmp.Close())
	if err == nil && version.Digest != "" {
		if check != nil {
			err = check()
		}
		if err == nil {
			err = os.Rename(name, dst)
		}
		if err == nil {
			return version, nil
		}
	}
	cleanup.Remove(name)
	return fileVersion{}, err
}

// Both rewind and recovery replace only the workspace version they own.
// A successful change needs rollback even if its directory sync fails.
func (j rewindJournal) restoreVersion(target entry, snapshot string, from, to fileVersion) (bool, error) {
	checkParent := func() error {
		same, err := j.sameParent(target)
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("parent directory changed during rewind")
		}
		return nil
	}
	check := func() error {
		current, err := currentVersion(target.Path)
		if err != nil {
			return err
		}
		if current != from {
			return fmt.Errorf("file changed during rewind")
		}
		return checkParent()
	}
	switch {
	case from == to:
		return false, check()
	case to.Digest == "":
		if err := check(); err != nil {
			return false, err
		}
		if err := os.Remove(target.Path); err != nil {
			return false, err
		}
	default:
		// Parent creation is part of the journal. Never recreate it here.
		if err := checkParent(); err != nil {
			return false, err
		}
		if _, err := copySnapshot(snapshot, target.Path, to, check); err != nil {
			return false, err
		}
	}
	return true, fs.SyncDirectory(filepath.Dir(target.Path))
}

func secureDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}
