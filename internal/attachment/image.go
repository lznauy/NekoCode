package attachment

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

const MaxImageBytes = 20 << 20

// Preserve existing attachment paths. Other valid session names live in a
// separate directory so they cannot collide with legacy deletion markers.
var legacyImageID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

const (
	namedSessions  = ".named"
	pendingDeletes = ".pending"
)

func imageRoot() string {
	return filepath.Join(fs.NekocodeHome(), "tmp", "images")
}

// A storage namespace may be absent before first use. An existing namespace
// must be a real directory, as session paths are also used for access grants.
func imageNamespace(name string) (string, error) {
	dir := filepath.Join(imageRoot(), name)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return dir, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("invalid attachment storage directory %s", dir)
	}
	return dir, nil
}

func ImageDir(sessionID string) (string, error) {
	if err := fs.ValidateSessionID(sessionID); err != nil {
		return "", err
	}
	if !filepath.IsLocal(sessionID) {
		return "", fmt.Errorf("invalid attachment session id")
	}
	if legacyImageID.MatchString(sessionID) {
		return filepath.Join(imageRoot(), sessionID), nil
	}
	dir, err := imageNamespace(namedSessions)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sessionID), nil
}

// CanonicalSessionFile returns the expected path under a real session
// directory. A platform alias may name the storage root, never the session.
func CanonicalSessionFile(sessionID, path string) (string, error) {
	dir, err := ImageDir(sessionID)
	if err != nil {
		return "", err
	}
	if filepath.Dir(path) != dir || filepath.Clean(path) != path {
		return "", fmt.Errorf("image is outside this session")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", err
	}
	expected := filepath.Join(parent, sessionID, filepath.Base(path))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if resolved != expected {
		return "", fmt.Errorf("image attachment path changed")
	}
	return expected, nil
}

// ReadSessionFile reads a managed attachment while keeping the file lookup
// inside the same session directory that passed validation.
func ReadSessionFile(ctx context.Context, sessionID, path string, maxBytes int64) ([]byte, error) {
	canonical, err := CanonicalSessionFile(sessionID, path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(canonical)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	opened, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !os.SameFile(info, opened) {
		return nil, errors.New("attachment directory changed")
	}
	return fs.ReadRegularFileAt(ctx, root, filepath.Base(canonical), maxBytes)
}

func SaveImage(sessionID string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("clipboard image is empty")
	}
	if len(data) > MaxImageBytes {
		return "", fmt.Errorf("clipboard image exceeds 20 MiB limit")
	}
	ext, err := imageExtension(data)
	if err != nil {
		return "", err
	}
	// Compress before writing: the stored bytes are final and are reused
	// verbatim on every provider re-encode, keeping the prompt-cache prefix
	// byte-stable.
	data, ext = compressForStorage(data, ext)
	dir, err := ImageDir(sessionID)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create attachment directory: %w", err)
	}
	if allowed, err := pathWithinResolvedRoot(imageRoot(), dir); err != nil || !allowed {
		if err != nil {
			return "", fmt.Errorf("resolve attachment directory: %w", err)
		}
		return "", fmt.Errorf("attachment session directory escapes temporary image storage")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("secure attachment directory: %w", err)
	}
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("name attachment: %w", err)
	}
	path := filepath.Join(dir, "paste-"+hex.EncodeToString(random)+ext)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("save clipboard image: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("save clipboard image: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("save clipboard image: %w", err)
	}
	return path, nil
}

func DeleteImage(path string) error {
	root := imageRoot()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || len(rel) < 3 || rel[:3] == ".."+string(filepath.Separator) {
		return fmt.Errorf("attachment path is outside temporary image storage")
	}
	if _, err := os.Lstat(abs); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	allowed, err := pathWithinResolvedRoot(root, filepath.Dir(abs))
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("attachment path resolves outside temporary image storage")
	}
	if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func pathWithinResolvedRoot(root, path string) (bool, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false, err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil {
		return false, err
	}
	return rel == "." || (rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))), nil
}

func DeleteSession(sessionID string) error {
	dir, err := ImageDir(sessionID)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// OpenImageStore runs recovery at the first window's startup. Other windows
// can have unsaved drafts or a deletion in progress. Hold a shared lease until
// close so neither can be mistaken for abandoned storage.
func OpenImageStore(reconcile func()) (*os.File, error) {
	dir := filepath.Join(fs.NekocodeHome(), "tmp")
	unlock, err := filelock.Acquire(filepath.Join(dir, "images-startup.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	open := func() (*os.File, error) { return filelock.OpenInRoot(root, "images-active.lock") }
	lease, err := open()
	if err != nil {
		return nil, err
	}
	first, err := filelock.TryLock(lease)
	if err != nil {
		_ = lease.Close()
		return nil, err
	}
	if first {
		func() {
			defer cleanup.Close(lease)
			reconcile()
		}()
		lease, err = open()
		if err != nil {
			return nil, err
		}
	}
	ok, err := filelock.TryShared(lease)
	if !ok || err != nil {
		_ = lease.Close()
		if err == nil {
			err = errors.New("attachment recovery is active")
		}
		return nil, err
	}
	return lease, nil
}

// ReconcileSessionImages recovers staged attachment transactions and
// removes ordinary image directories whose owning session was never persisted.
// If session state cannot be determined, attachments are preserved fail-closed.
func ReconcileSessionImages(sessionExists func(string) (bool, error)) error {
	if sessionExists == nil {
		return nil
	}
	root := imageRoot()
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list session image storage: %w", err)
	}
	var cleanupErrors []error
	reconcile := func(id, path string, staged bool) {
		exists, err := sessionExists(id)
		if err == nil {
			switch {
			case !exists:
				err = os.RemoveAll(path)
			case staged:
				var target string
				target, err = ImageDir(id)
				if err == nil {
					err = os.Rename(path, target)
				}
			}
		}
		if err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("recover session attachments %s: %w", path, err))
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(root, name)
		switch {
		case name == namedSessions || name == pendingDeletes:
			if !entry.IsDir() {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("invalid attachment storage directory %s", path))
				continue
			}
			children, err := os.ReadDir(path)
			if err != nil {
				cleanupErrors = append(cleanupErrors, err)
				continue
			}
			for _, child := range children {
				id := child.Name()
				if child.IsDir() && fs.ValidateSessionID(id) == nil && (name == pendingDeletes || !legacyImageID.MatchString(id)) {
					reconcile(id, filepath.Join(path, id), name == pendingDeletes)
				}
			}
		case entry.IsDir() && legacyImageID.MatchString(name):
			reconcile(name, path, false)
		case entry.IsDir():
			if id, ok := stagedSessionID(name); ok {
				reconcile(id, path, true)
			}
		}
	}
	return errors.Join(cleanupErrors...)
}

func stagedSessionID(name string) (string, bool) {
	const prefix = ".deleting-"
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(name, prefix)
	separator := strings.LastIndexByte(rest, '-')
	if separator <= 0 || len(rest)-separator-1 != 16 {
		return "", false
	}
	if _, err := hex.DecodeString(rest[separator+1:]); err != nil {
		return "", false
	}
	sessionID := rest[:separator]
	return sessionID, legacyImageID.MatchString(sessionID)
}

// SessionDelete stages a session attachment directory with an atomic rename,
// allowing callers to restore it if deleting the owning session record fails.
type SessionDelete struct {
	dir    string
	staged string
}

func BeginSessionDelete(sessionID string) (*SessionDelete, error) {
	dir, err := ImageDir(sessionID)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); os.IsNotExist(err) {
		return &SessionDelete{dir: dir}, nil
	} else if err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("invalid attachment session directory %s", dir)
	}
	// The owning session serializes deletion. Keep the complete session ID in
	// its own component, including when it already fills a filesystem name.
	pending, err := imageNamespace(pendingDeletes)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(pending, 0700); err != nil {
		return nil, err
	}
	staged := filepath.Join(pending, sessionID)
	if _, err := os.Lstat(staged); err == nil {
		return nil, fmt.Errorf("attachment deletion already pending for %q", sessionID)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.Rename(dir, staged); err != nil {
		return nil, fmt.Errorf("stage session attachments: %w", err)
	}
	return &SessionDelete{dir: dir, staged: staged}, nil
}

func (d *SessionDelete) Rollback() error {
	if d == nil || d.staged == "" {
		return nil
	}
	if err := os.Rename(d.staged, d.dir); err != nil {
		return fmt.Errorf("restore session attachments: %w", err)
	}
	d.staged = ""
	return nil
}

func (d *SessionDelete) Commit() error {
	if d == nil || d.staged == "" {
		return nil
	}
	if err := os.RemoveAll(d.staged); err != nil {
		return fmt.Errorf("remove staged session attachments: %w", err)
	}
	d.staged = ""
	return nil
}

func imageExtension(data []byte) (string, error) {
	mime := http.DetectContentType(data)
	if mime == "application/octet-stream" && len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		mime = "image/webp"
	}
	switch mime {
	case "image/png":
		return ".png", nil
	case "image/jpeg":
		return ".jpg", nil
	case "image/gif":
		return ".gif", nil
	case "image/webp":
		return ".webp", nil
	default:
		return "", fmt.Errorf("unsupported clipboard image type %q", mime)
	}
}
