//go:build unix

package fs

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// FileRevision identifies the open file and its current revision for disposable indexes.
// ctime detects in-place restores that preserve both mtime and size.
// Empty values indicate that the filesystem could not supply a revision.
func FileRevision(f *os.File) (identity, revision string) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", ""
	}
	identity = fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	return identity, fmt.Sprintf("%s:%d:%d:%d:%d:%d", identity, st.Size, st.Ctim.Sec, st.Ctim.Nsec, st.Mtim.Sec, st.Mtim.Nsec)
}
