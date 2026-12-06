package atomicfile

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func preserveAccess(original, tmp *os.File) error {
	var source, dest unix.Stat_t
	if err := unix.Fstat(int(original.Fd()), &source); err != nil {
		return err
	}
	if source.Nlink != 1 {
		return errHardLinks
	}
	if err := unix.Fstat(int(tmp.Fd()), &dest); err != nil {
		return err
	}
	if err := preserveInodeFlags(original, tmp); err != nil {
		return fmt.Errorf("preserve inode flags: %w", err)
	}
	oldAttrs, err := fileAttributes(original)
	if err != nil {
		return err
	}
	// Setting user attributes requires write permission, even through an
	// already-open descriptor. The final owner or mode may remove that access.
	if dest.Mode&0200 == 0 {
		if err := tmp.Chmod(0600); err != nil {
			return err
		}
	}
	for name, value := range oldAttrs {
		if strings.HasPrefix(name, "user.") {
			if err := unix.Fsetxattr(int(tmp.Fd()), name, []byte(value), 0); err != nil {
				return fmt.Errorf("preserve %s: %w", name, err)
			}
		}
	}
	if dest.Uid != source.Uid || dest.Gid != source.Gid {
		if err := tmp.Chown(int(source.Uid), int(source.Gid)); err != nil {
			// Linux can clear set-ID bits and file capabilities on an
			// unprivileged content write, even when the inode stays in place.
			_, hasCaps := oldAttrs["security.capability"]
			if errors.Is(err, os.ErrPermission) && source.Mode&(unix.S_ISUID|unix.S_ISGID) == 0 && !hasCaps {
				return fmt.Errorf("%w: %w", errPreserveOwner, err)
			}
			return fmt.Errorf("preserve owner and group: %w", err)
		}
	}
	// A chmod can update an inherited ACL's mask. Compare extended metadata
	// after setting the mode and before staging any content.
	if err := tmp.Chmod(os.FileMode(source.Mode & 0777)); err != nil {
		return err
	}
	newAttrs, err := fileAttributes(tmp)
	if err != nil {
		return err
	}
	if maps.Equal(oldAttrs, newAttrs) {
		return nil
	}
	// Chmod can change the ACL mask. Restore it last and require
	// kernel-managed attributes to match without modifying them.
	const acl = "system.posix_acl_access"
	if value, ok := oldAttrs[acl]; ok {
		if err := unix.Fsetxattr(int(tmp.Fd()), acl, []byte(value), 0); err != nil {
			return fmt.Errorf("preserve %s: %w", acl, err)
		}
	} else if _, inherited := newAttrs[acl]; inherited {
		if err := unix.Fremovexattr(int(tmp.Fd()), acl); err != nil {
			return err
		}
	}
	newAttrs, err = fileAttributes(tmp)
	if err != nil {
		return err
	}
	if !maps.Equal(oldAttrs, newAttrs) {
		return errors.New("cannot atomically preserve this file's extended permissions or attributes")
	}

	return nil
}

// These policy bits come from linux/fs.h. Extents, inline data and other
// kernel-managed layout flags can legitimately differ on an empty inode.
func preserveInodeFlags(original, tmp *os.File) error {
	const (
		userModifiable = 0x000380ff // FS_FL_USER_MODIFIABLE
		noCompress     = 0x00000400 // FS_NOCOMP_FL
		journalData    = 0x00004000 // FS_JOURNAL_DATA_FL
		noCOW          = 0x00800000 // FS_NOCOW_FL
		dax            = 0x02000000 // FS_DAX_FL
		projectInherit = 0x20000000 // FS_PROJINHERIT_FL
		policy         = userModifiable | noCompress | journalData | noCOW | dax | projectInherit
		readOnly       = 0x30 // FS_IMMUTABLE_FL | FS_APPEND_FL
	)
	source, err := unix.IoctlGetInt(int(original.Fd()), unix.FS_IOC_GETFLAGS)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil
	}
	if err != nil {
		return err
	}
	if source&readOnly != 0 {
		return errors.New("cannot replace an immutable or append-only file")
	}
	fd := int(tmp.Fd())
	dest, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
	if err != nil {
		return err
	}
	// Encryption and integrity protection are controlled by the filesystem.
	// Publishing a file with different protection requires a dedicated API.
	const protected = 0x00000800 | unix.FS_VERITY_FL // FS_ENCRYPT_FL | FS_VERITY_FL
	if (source^dest)&protected != 0 {
		return errors.New("replacement has different filesystem protection")
	}
	if (source^dest)&policy == 0 {
		return nil
	}
	if err := unix.IoctlSetPointerInt(fd, unix.FS_IOC_SETFLAGS, (dest&^policy)|(source&policy)); err != nil {
		return err
	}
	after, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
	if err != nil {
		return err
	}
	if (source^after)&policy != 0 {
		return errors.New("filesystem did not apply the original policy flags")
	}
	return nil
}

func fileAttributes(file *os.File) (map[string]string, error) {
	fd := int(file.Fd())
	size, err := unix.Flistxattr(fd, nil)
	if errors.Is(err, unix.ENOTSUP) || (err == nil && size == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]byte, size)
	size, err = unix.Flistxattr(fd, names)
	if err != nil {
		return nil, err
	}
	attrs := make(map[string]string)
	for _, name := range strings.Split(strings.TrimRight(string(names[:size]), "\x00"), "\x00") {
		if name == "" {
			continue
		}
		length, err := unix.Fgetxattr(fd, name, nil)
		if err != nil {
			return nil, err
		}
		value := make([]byte, length)
		n, err := unix.Fgetxattr(fd, name, value)
		if err != nil {
			return nil, err
		}
		if n > len(value) {
			return nil, errors.New("file attributes changed while preparing replacement")
		}
		attrs[name] = string(value[:n])
	}
	return attrs, nil
}

func changeTime(_ *os.File, info os.FileInfo) (time.Time, error) {
	return time.Unix(info.Sys().(*syscall.Stat_t).Ctim.Unix()), nil
}

func createNoReplace(staged, path string) error {
	err := unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return linkNoReplace(staged, path)
	}
	return err
}

// An unreadable directory cannot supply an fsync handle. Pin this specific
// mount through the staged inode, even if the new file will have mode 000.
func unlistableParentSync(staged *os.File) (func(bool) error, error) {
	fd, err := unix.FcntlInt(staged.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return func(published bool) error {
		var flush error
		if published {
			flush = unix.Syncfs(fd)
		}
		return errors.Join(flush, unix.Close(fd))
	}, nil
}

// Older kernels and filesystems may omit the mount-root attribute. In that
// case publish still handles EBUSY from rename.
func isFileMount(path string) bool {
	var stat unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_DONT_SYNC, unix.STATX_BASIC_STATS, &stat)
	return err == nil && stat.Attributes_mask&stat.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}
