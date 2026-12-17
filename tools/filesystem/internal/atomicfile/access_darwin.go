package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func preserveAccess(original, tmp *os.File) error {
	var source unix.Stat_t
	if err := unix.Fstat(int(original.Fd()), &source); err != nil {
		return err
	}
	if source.Nlink != 1 {
		return errHardLinks
	}
	// fcopyfile copies the source owner, mode and native ACL. No file data
	// is staged until those permissions have been established.
	fcopyfile, err := purego.Dlsym(purego.RTLD_DEFAULT, "fcopyfile")
	if err != nil {
		return err
	}
	const copyfileMetadata = 7 // COPYFILE_ACL | COPYFILE_STAT | COPYFILE_XATTR in copyfile.h
	if result, _, errno := purego.SyscallN(fcopyfile, original.Fd(), tmp.Fd(), 0, copyfileMetadata); int32(result) != 0 {
		return fmt.Errorf("preserve original file metadata: %w", unix.Errno(errno))
	}
	var dest unix.Stat_t
	if err := unix.Fstat(int(tmp.Fd()), &dest); err != nil {
		return err
	}
	if dest.Uid != source.Uid || dest.Gid != source.Gid || dest.Mode != source.Mode {
		return fmt.Errorf("cannot preserve original owner, group or mode")
	}
	return nil
}

func changeTime(_ *os.File, info os.FileInfo) (time.Time, error) {
	return time.Unix(info.Sys().(*syscall.Stat_t).Ctimespec.Unix()), nil
}

func createNoReplace(staged, path string) error {
	err := unix.RenamexNp(staged, path, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return linkNoReplace(staged, path)
	}
	return err
}

// Darwin has no syncfs. An execute/write-only directory cannot supply a
// directory handle, so use sync only for this permission combination.
func unlistableParentSync(_ *os.File) (func(bool) error, error) {
	return func(published bool) error {
		if published {
			return unix.Sync()
		}
		return nil
	}, nil
}
