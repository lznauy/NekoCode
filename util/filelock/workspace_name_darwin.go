package filelock

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// The volume containing the nearest existing ancestor determines how the
// namespace will compare the names of children that do not yet exist.
func workspaceName(path string) string {
	const pcCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's unistd.h
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		sensitive, err := unix.Pathconf(p, pcCaseSensitive)
		if err == nil && sensitive > 0 {
			return norm.NFC.String(path)
		}
		if !errors.Is(err, os.ErrNotExist) || p == filepath.Dir(p) {
			return norm.NFC.String(cases.Fold().String(path))
		}
	}
}
