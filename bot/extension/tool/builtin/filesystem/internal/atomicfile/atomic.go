package atomicfile

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"nekocode/util/filelock"
	"nekocode/util/fs"
)

var errHardLinks = errors.New("cannot atomically replace a file with multiple hard links")
var errPreserveOwner = errors.New("cannot preserve original owner or group on the replacement")

// ErrPublished marks failures after a visible mutation. Callers must invalidate cached evidence.
var ErrPublished = errors.New("file changed before the write operation could finish")
var errChanged = errors.New("write target changed; read the current version and retry")

// Snapshot holds the original bytes and the identity and metadata of the handle
// they came from. Its zero value describes an absent file.
type Snapshot struct {
	Data   []byte
	info   os.FileInfo
	change time.Time
}

func Read(ctx context.Context, path string) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return Snapshot{}, err
	}
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	s, err := version(f)
	if err != nil {
		return Snapshot{}, err
	}
	s.Data, err = io.ReadAll(f)
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	if err == nil {
		err = s.checkIdentity(path, f)
	}
	if err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

func version(f *os.File) (Snapshot, error) {
	info, err := f.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	change, err := changeTime(f, info)
	return Snapshot{info: info, change: change}, err
}

func (s Snapshot) checkIdentity(path string, f *os.File) error {
	v, err := version(f)
	if err != nil {
		return err
	}
	atPath, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return errChanged
	}
	if err != nil {
		return err
	}
	if !os.SameFile(s.info, v.info) || !os.SameFile(v.info, atPath) ||
		s.info.Mode() != v.info.Mode() || s.info.Size() != v.info.Size() ||
		!s.info.ModTime().Equal(v.info.ModTime()) || !s.change.Equal(v.change) {
		return errChanged
	}
	return nil
}

// Also compare bytes on filesystems with coarse timestamps. ReadAt preserves
// the caller's file offset and stops at the size of the expected version.
func (s Snapshot) checkContents(path string, f *os.File) error {
	buf := make([]byte, min(len(s.Data), 32<<10))
	for offset := 0; offset < len(s.Data); {
		n := min(len(buf), len(s.Data)-offset)
		_, err := f.ReadAt(buf[:n], int64(offset))
		if errors.Is(err, io.EOF) {
			return errChanged
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(buf[:n], s.Data[offset:offset+n]) {
			return errChanged
		}
		offset += n
	}
	return s.checkIdentity(path, f)
}

// Write requires write access when overwriting an existing file. New files
// retain normal umask semantics.
func Write(path string, data []byte, expected Snapshot) error {
	// The mount can have different ownership, attributes, or free space than
	// its containing directory. Staging there cannot replace its root.
	if expected.info != nil && isFileMount(path) {
		return overwriteInPlace(path, data, expected)
	}
	return publish(path, data, expected, os.O_RDWR)
}

// Replace updates an existing directory entry using rename permissions.
func Replace(path string, data []byte, expected Snapshot) error {
	if expected.info == nil {
		return errChanged
	}
	return publish(path, data, expected, os.O_RDONLY)
}

func publish(path string, data []byte, expected Snapshot, access int) (result error) {
	existing := expected.info != nil
	mode := os.FileMode(0644)
	if existing {
		mode = 0600
	}
	staged := filepath.Join(filepath.Dir(path), ".nekocode-write-"+rand.Text())
	tmp, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if existing && access == os.O_RDWR && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)) {
			return overwriteInPlace(path, data, expected)
		}
		return err
	}
	defer os.Remove(staged)
	if existing {
		if err := expected.prepareReplacement(path, tmp, access); err != nil {
			closeErr := tmp.Close()
			// A group member can write the original without being allowed to
			// assign its ownership to a new inode. Keep the shared inode.
			if closeErr == nil && access == os.O_RDWR && errors.Is(err, errPreserveOwner) {
				return overwriteInPlace(path, data, expected)
			}
			return errors.Join(err, closeErr)
		}
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err != nil {
		return errors.Join(err, tmp.Close())
	}
	finish, err := parentSync(tmp)
	if err != nil {
		return errors.Join(err, tmp.Close())
	}
	published := false
	defer func() {
		if err := finish(published); err != nil {
			if published {
				err = fmt.Errorf("%w: sync parent directory: %w", ErrPublished, err)
			}
			result = errors.Join(result, err)
		}
	}()
	if err := tmp.Close(); err != nil {
		return err
	}
	if existing {
		err = expected.commitReplacement(path, staged, access)
		if access == os.O_RDWR && errors.Is(err, syscall.EBUSY) {
			// Single-file bind mounts are writable but cannot be renamed over.
			return overwriteInPlace(path, data, expected)
		}
	} else {
		err = createNoReplace(staged, path)
		if errors.Is(err, os.ErrExist) {
			return errors.Join(errChanged, err)
		}
	}
	published = err == nil || errors.Is(err, ErrPublished)
	return err
}

// The staging file pins this mount until the callback has acquired any handle
// it needs. Only a directory that permits traversal and denies opening needs
// a volume-wide flush. All other publications use the ordinary directory sync.
func parentSync(staged *os.File) (func(bool) error, error) {
	dir, err := os.Open(filepath.Dir(staged.Name()))
	if errors.Is(err, os.ErrPermission) {
		return unlistableParentSync(staged)
	}
	if err != nil {
		return nil, err
	}
	return func(published bool) error {
		if published {
			return fs.SyncAndCloseDirectory(dir)
		}
		return dir.Close()
	}, nil
}

func linkNoReplace(staged, path string) error {
	if err := os.Link(staged, path); err != nil {
		return err
	}
	// Remove the temporary name before the caller syncs the directory.
	if err := os.Remove(staged); err != nil {
		return errors.Join(ErrPublished, err)
	}
	return nil
}

func (s Snapshot) commitReplacement(path, staged string, access int) error {
	f, err := fs.OpenRegularFileWithFlags(path, access, 0)
	if err != nil {
		return err
	}
	err = filelock.CheckFileReplacement(path)
	if err == nil {
		err = s.checkContents(path, f)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	// Close before renaming for Windows. Generic rename has no inode-CAS
	// operation; the path lock serializes cooperating writers across this gap.
	return os.Rename(staged, path)
}

// A writable file in a non-writable directory cannot be replaced by rename.
// Keep its inode, delay truncation until the write succeeds and restore the
// overwritten bytes if the filesystem reports a write, truncate or sync error.
func overwriteInPlace(path string, data []byte, expected Snapshot) (err error) {
	f, err := fs.OpenRegularFileWithFlags(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			if err == nil {
				err = ErrPublished
			}
			err = errors.Join(err, closeErr)
		}
	}()
	if err := filelock.CheckFileReplacement(path); err != nil {
		return err
	}
	if err := expected.checkContents(path, f); err != nil {
		return err
	}
	before := expected.Data
	// Write reports the committed prefix even if a later syscall fails.
	n, err := f.Write(data)
	restoreBytes := min(n, len(before))
	if err == nil && len(data) < len(before) {
		err = f.Truncate(int64(len(data)))
		if err == nil {
			restoreBytes = len(before)
		}
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		return nil
	}
	var rollback error
	if restoreBytes > 0 {
		_, rollback = f.WriteAt(before[:restoreBytes], 0)
	}
	if n > len(before) {
		rollback = errors.Join(rollback, f.Truncate(int64(len(before))))
	}
	if restoreBytes > 0 || n > len(before) {
		rollback = errors.Join(rollback, f.Sync())
	}
	if rollback != nil {
		return errors.Join(ErrPublished, err, fmt.Errorf("restore previous contents: %w", rollback))
	}
	return err
}

func (s Snapshot) prepareReplacement(path string, tmp *os.File, access int) error {
	original, err := fs.OpenRegularFileWithFlags(path, access, 0)
	if err != nil {
		return err
	}
	err = s.checkIdentity(path, original)
	if err == nil {
		err = preserveAccess(original, tmp)
	}
	return errors.Join(err, original.Close())
}
