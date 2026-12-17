package filelock

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// A future name has no inode. Consult the existing parent directory since
// ext4 and F2FS can enable Unicode case folding per directory. On filesystems
// with unknown naming rules, a folded claim conservatively serializes aliases.
func workspaceName(path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		var fs unix.Statfs_t
		err := unix.Statfs(dir, &fs)
		if errors.Is(err, os.ErrNotExist) && dir != filepath.Dir(dir) {
			continue
		}
		if err == nil {
			switch uint32(fs.Type) {
			case unix.EXT4_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
				fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
				if err == nil {
					flags, err := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
					_ = unix.Close(fd)
					const fsCasefold = 0x40000000 // FS_CASEFOLD_FL in linux/fs.h
					if err == nil && flags&fsCasefold == 0 {
						return path
					}
				}
			case unix.TMPFS_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.OVERLAYFS_SUPER_MAGIC:
				return path
			}
		}
		return norm.NFC.String(cases.Fold().String(path))
	}
}
