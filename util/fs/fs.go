// Package fs provides filesystem path and I/O helpers.
package fs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

// UserHomeDir requires an absolute path for user-level state.
func UserHomeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("user home directory must be absolute: %q", home)
	}
	return home, nil
}

// NekocodeHome returns the user-level ~/.nekocode directory path.
func NekocodeHome() string {
	home, err := UserHomeDir()
	if err != nil {
		// Standalone path helpers may also be used before application startup.
		account, lookupErr := user.Current()
		if lookupErr != nil || !filepath.IsAbs(account.HomeDir) {
			panic(fmt.Errorf("resolve NekoCode home: %w", err))
		}
		home = account.HomeDir
	}
	return filepath.Join(home, ".nekocode")
}

// WorkspaceLocksDir is shared by writers across all session directories.
const WorkspaceLocksDir = ".workspace-locks"

// ValidateSessionComponent checks IDs stored both as filenames and JSON strings.
func ValidateSessionComponent(id string) error {
	if !utf8.ValidString(id) || strings.TrimSpace(id) == "" || id == "." || id == ".." ||
		filepath.Base(id) != id || strings.ContainsAny(id, `/\`) || strings.IndexByte(id, 0) >= 0 {
		return fmt.Errorf("invalid session id: %q", id)
	}
	return nil
}

// ValidateSessionID also excludes the shared lock directory in the session root.
func ValidateSessionID(id string) error {
	if strings.EqualFold(strings.TrimRight(id, " ."), WorkspaceLocksDir) {
		return fmt.Errorf("reserved session id: %q", id)
	}
	return ValidateSessionComponent(id)
}

var worktreeID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

func ValidWorktreeID(id string) bool { return worktreeID.MatchString(id) }

// WorktreeCheckoutPath identifies a task's private directory before Git creates
// it. Both admission and the checkout owner must use the same location.
func WorktreeCheckoutPath(parent, id string) (string, error) {
	if !ValidWorktreeID(parent) || !ValidWorktreeID(id) {
		return "", fmt.Errorf("invalid session or task ID")
	}
	home, err := UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".nekocode", "worktrees", parent, id, "tree"), nil
}

// NekocodeLogDir returns the user-level ~/.nekocode/logs directory path.
// All runtime log output (debug logs, panic logs) should live here, not /tmp.
func NekocodeLogDir() string {
	return filepath.Join(NekocodeHome(), "logs")
}

// NekocodeDataDir returns a user-level ~/.nekocode/<subdir> data directory path.
// Used for runtime artifacts that are not logs (edit undo snapshots, exports, ...).
func NekocodeDataDir(subdir string) string {
	return filepath.Join(NekocodeHome(), subdir)
}

// NekocodeDirs returns the project-level and user-level .nekocode/<subdir> directories.
func NekocodeDirs(subdir string) []string {
	cwd, _ := os.Getwd()
	return NekocodeDirsAt(cwd, subdir)
}

// NekocodeDirsAt pins project discovery to an instance's root directory.
func NekocodeDirsAt(root, subdir string) []string {
	var dirs []string
	if root != "" {
		dirs = append(dirs, filepath.Join(root, ".nekocode", subdir))
	}
	dirs = append(dirs, filepath.Join(NekocodeHome(), subdir))
	return dirs
}

// WriteFileWithDir creates parent directories and writes data to path.
//
// Deprecated: Create the parent directory and choose the permissions and write
// operation appropriate to the file. Use WritePrivateAtomic for private state.
func WriteFileWithDir(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		return err
	}
	return os.Chmod(path, perm)
}

// WritePrivateAtomic replaces path with a complete 0600 file. The parent
// directory must already exist. Readers opening path see either version.
func WritePrivateAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nekocode-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// MarshalBoundedJSON indents small documents and falls back to compact JSON
// when the whitespace alone would exceed the file's read limit.
func MarshalBoundedJSON(v any, maxBytes int) ([]byte, error) {
	compact, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(compact) > maxBytes {
		return nil, fmt.Errorf("JSON configuration exceeds %d bytes", maxBytes)
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, compact, "", "  "); err != nil {
		return nil, err
	}
	if formatted.Len() >= maxBytes {
		return compact, nil
	}
	formatted.WriteByte('\n')
	return formatted.Bytes(), nil
}

// SyncAndCloseDirectory publishes directory-entry changes on systems that
// support fsync on a directory. Windows only supports flushing the file
// contents, which writers must do before renaming a new file into place.
func SyncAndCloseDirectory(dir *os.File) error {
	var err error
	if runtime.GOOS != "windows" {
		err = dir.Sync()
	}
	return errors.Join(err, dir.Close())
}

// ReadJSONFile reads a JSON file and unmarshals it into T.
func ReadJSONFile[T any](path string) (T, error) {
	var zero T
	file, err := OpenRegularFile(path)
	if err != nil {
		return zero, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return zero, err
	}
	var result T
	if err := json.Unmarshal(data, &result); err != nil {
		return zero, err
	}
	return result, nil
}
