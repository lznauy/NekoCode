package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func (m *Manager) changed(entry entry) (bool, ChangeKind, error) {
	current, err := os.Open(entry.Path)
	if errors.Is(err, os.ErrNotExist) {
		if entry.Before == "absent" {
			return false, "", nil
		}
		return true, ChangeDeleted, nil
	}
	if err != nil {
		return false, "", fmt.Errorf("checkpoint: inspect result %s: %w", entry.Path, err)
	}
	defer current.Close()
	info, err := current.Stat()
	if err != nil {
		return false, "", fmt.Errorf("checkpoint: stat result %s: %w", entry.Path, err)
	}
	if !info.Mode().IsRegular() {
		return false, "", fmt.Errorf("checkpoint: unsupported non-file result %s", entry.Path)
	}
	if entry.Before == "absent" {
		return true, ChangeCreated, nil
	}
	before, err := os.Open(filepath.Join(m.activeDir(), entry.Snapshot))
	if err != nil {
		return false, "", fmt.Errorf("checkpoint: read snapshot %s: %w", entry.Path, err)
	}
	defer before.Close()
	snapshotInfo, err := before.Stat()
	if err != nil {
		return false, "", fmt.Errorf("checkpoint: stat snapshot %s: %w", entry.Path, err)
	}
	if !snapshotInfo.Mode().IsRegular() {
		return false, "", fmt.Errorf("checkpoint: unsupported non-file snapshot %s", entry.Path)
	}
	if info.Size() != snapshotInfo.Size() || uint32(info.Mode().Perm()) != entry.Mode {
		return true, ChangeModified, nil
	}
	equal, err := equalFileContents(current, before)
	if err != nil {
		return false, "", fmt.Errorf("checkpoint: compare result %s: %w", entry.Path, err)
	}
	return !equal, ChangeModified, nil
}

// equalFileContents compares regular files with bounded memory.
func equalFileContents(a, b io.Reader) (bool, error) {
	var left, right [32 * 1024]byte
	for {
		na, errA := io.ReadFull(a, left[:])
		if errA != nil && errA != io.EOF && errA != io.ErrUnexpectedEOF {
			return false, errA
		}
		nb, errB := io.ReadFull(b, right[:])
		if errB != nil && errB != io.EOF && errB != io.ErrUnexpectedEOF {
			return false, errB
		}
		if !bytes.Equal(left[:na], right[:nb]) {
			return false, nil
		}
		if na < len(left) {
			return true, nil
		}
	}
}

type fileState struct {
	exists bool
	data   []byte
	mode   os.FileMode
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
	if err := os.MkdirAll(parent, 0o755); err != nil {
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
