package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

// A combined save publishes MCP first. Replacing the main file commits the
// pair. Until then the previous MCP document is kept in a private undo record.
// Individual files remain editable by other clients and keep their own schema.
type configUndo struct {
	MainPath    string `json:"main_path"`
	MCPPath     string `json:"mcp_path"`
	OldMainHash string `json:"old_main_hash"`
	NewMCPHash  string `json:"new_mcp_hash"`
	OldMCP      []byte `json:"old_mcp"` // nil means the file did not exist
}

func configUndoPath() string {
	return filepath.Join(fs.NekocodeDataDir("locks"), "config.pending.json")
}

func configLockPath() string {
	return filepath.Join(fs.NekocodeDataDir("locks"), "config.lock")
}

func configHash(data []byte) string {
	if data == nil {
		return "missing"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func restoreConfigFile(path string, before []byte) error {
	if before == nil {
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if err := fs.WritePrivateAtomic(path, before); err != nil {
		return err
	}
	return fs.SyncDirectory(filepath.Dir(path))
}

func (u configUndo) persist() error {
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	path := configUndoPath()
	if err := fs.WritePrivateAtomic(path, data); err != nil {
		return err
	}
	return fs.SyncDirectory(filepath.Dir(path))
}

func clearConfigUndo() error {
	path := configUndoPath()
	if err := os.Remove(path); err != nil {
		return err
	}
	return fs.SyncDirectory(filepath.Dir(path))
}

// Writers and recovery pass this gate. Recovery follows the normal
// config-lock then MCP-target-lock order, including for symlinked user files.
func lockSettings(ctx context.Context) (func(), error) {
	unlock, err := filelock.AcquireContext(ctx, configLockPath())
	if err != nil {
		return nil, err
	}
	if err := recoverSettings(ctx); err != nil {
		unlock()
		return nil, fmt.Errorf("recover pending settings save: %w", err)
	}
	return unlock, nil
}

// A writer creates a permanent lock before changing either file. Until the
// first writer arrives a reader can take a snapshot without creating anything.
func readSettings[T any](ctx context.Context, read func() (T, error)) (T, error) {
	var zero T
	path := configLockPath()
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		lock, err := fs.OpenRegularFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return zero, err
		}
		if lock != nil {
			if err := filelock.LockShared(ctx, lock); err != nil {
				_ = lock.Close()
				return zero, err
			}
		}
		if _, err := os.Lstat(configUndoPath()); !errors.Is(err, os.ErrNotExist) {
			if lock != nil {
				// Recovery needs exclusive access.
				if closeErr := lock.Close(); closeErr != nil {
					return zero, closeErr
				}
			}
			if err != nil {
				return zero, err
			}
			unlock, err := lockSettings(ctx)
			if err != nil {
				return zero, err
			}
			defer unlock()
			return read()
		}
		if lock != nil {
			defer cleanup.Close(lock)
			return read()
		}
		value, readErr := read()
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return value, readErr
		} else if err != nil {
			return zero, err
		}
		// A writer appeared during this read. Retry under its permanent lock.
	}
}

// Retain the existing lock name wherever the filesystem accepts it. A shared
// manifest can have a valid basename with no room left for the lock suffix.
func lockMCPManifest(ctx context.Context, path string) (func(), error) {
	release, err := filelock.AcquireContext(ctx, path+".lock")
	if !errors.Is(err, syscall.ENAMETOOLONG) {
		return release, err
	}
	key := sha256.Sum256([]byte(strings.ToLower(filepath.Base(path))))
	return filelock.AcquireContext(ctx, filepath.Join(filepath.Dir(path), fmt.Sprintf(".mcp-%x.lock", key)))
}

// LockProjectMCP serializes a resolved project's manifest with user settings
// recovery when both scopes edit the same file.
func LockProjectMCP(ctx context.Context, target string) (func(), error) {
	shared := isUserMCPTarget(target)
	releaseSettings := func() {}
	if shared {
		var err error
		releaseSettings, err = lockSettings(ctx)
		if err != nil {
			return nil, err
		}
	}
	releaseTarget, err := lockMCPManifest(ctx, target)
	if err != nil {
		releaseSettings()
		return nil, err
	}
	release := func() {
		releaseTarget()
		releaseSettings()
	}
	if !shared && isUserMCPTarget(target) {
		release()
		return nil, fmt.Errorf("MCP configuration source changed; reload and retry")
	}
	return release, nil
}

func recoverSettings(ctx context.Context) error {
	data, err := fs.ReadRegularFile(ctx, configUndoPath(), 2*maxMCPBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var undo configUndo
	if err := json.Unmarshal(data, &undo); err != nil {
		return err
	}
	main, err := configTarget(Path(), false)
	if err != nil {
		return err
	}
	mcp, release, err := lockUserMCP(ctx)
	if err != nil {
		return err
	}
	defer release()
	return undo.recover(ctx, main, mcp)
}

func (u configUndo) recover(ctx context.Context, main, mcp string) error {
	if u.MainPath != main || u.MCPPath != mcp || sameConfigTarget(main, mcp) || u.OldMainHash == "" || len(u.NewMCPHash) != sha256.Size*2 {
		return fmt.Errorf("configuration targets changed since the interrupted save; inspect %s", configUndoPath())
	}
	mainData, err := readMainConfigBytes(main, false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if configHash(mainData) == u.OldMainHash {
		data, err := fs.ReadRegularFile(ctx, mcp, maxMCPBytes)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// Only undo our exact replacement. Preserve any later independent edit.
		if configHash(data) == u.NewMCPHash {
			if err := restoreConfigFile(mcp, u.OldMCP); err != nil {
				return err
			}
		}
	}
	// The previous process may have exited between rename and directory sync.
	if err := fs.SyncDirectory(filepath.Dir(mcp)); err != nil {
		return err
	}
	if err := fs.SyncDirectory(filepath.Dir(main)); err != nil {
		return err
	}
	return clearConfigUndo()
}
