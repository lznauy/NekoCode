package checkpoint

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"nekocode/internal/fs"
)

const macKeyName = ".auth-key"

func (m *Manager) authKey() ([]byte, error) {
	if m.macKey != nil {
		return m.macKey, nil
	}
	key, err := m.acquireAuthKey()
	if err != nil {
		return nil, fmt.Errorf("checkpoint: load authentication key: %w", err)
	}
	m.macKey = key
	return m.macKey, nil
}

// Publish a complete key without replacing another manager's key.
func (m *Manager) acquireAuthKey() ([]byte, error) {
	if err := secureDir(m.root); err != nil {
		return nil, err
	}
	path := filepath.Join(m.root, macKeyName)
	// Older versions could leave an empty directory here after a failed
	// first turn named ".auth-key". Rmdir cannot unlink a concurrently
	// published key or discard a nonempty directory.
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		if err := syscall.Rmdir(path); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, fmt.Errorf("remove obsolete key directory: %w", err)
		}
	}
	key, err := readAuthKey(path)
	if !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	key = make([]byte, sha256.Size)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := publishAuthKey(m.root, path, key); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readAuthKey(path)
		}
		return nil, err
	}
	return key, nil
}

func readAuthKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("authentication key is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("authentication key permissions are %o, want 600", info.Mode().Perm())
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != sha256.Size {
		return nil, fmt.Errorf("authentication key has invalid length %d", len(key))
	}
	return key, nil
}

func publishAuthKey(root, target string, key []byte) error {
	file, err := os.CreateTemp(root, ".auth-key~*")
	if err != nil {
		return err
	}
	tmpName := file.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err = file.Chmod(0o600); err == nil {
		var written int
		written, err = file.Write(key)
		if err == nil && written != len(key) {
			err = fmt.Errorf("short authentication key write: %d of %d bytes", written, len(key))
		}
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = os.Link(tmpName, target)
	}
	if err == nil {
		err = fs.SyncDirectory(root)
	}
	return err
}
