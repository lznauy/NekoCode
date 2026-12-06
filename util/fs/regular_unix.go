//go:build unix

package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func openRegularFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|unix.O_NONBLOCK, perm)
}

func openRegularFileInRoot(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
}
