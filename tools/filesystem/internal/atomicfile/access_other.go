//go:build !linux && !windows && !darwin

package atomicfile

import (
	"errors"
	"os"
	"time"
)

func preserveAccess(original, tmp *os.File) error {
	return errors.New("this build cannot preserve existing file permissions during atomic replacement")
}

func changeTime(_ *os.File, _ os.FileInfo) (time.Time, error) { return time.Time{}, nil }
func createNoReplace(staged, path string) error               { return linkNoReplace(staged, path) }

func unlistableParentSync(_ *os.File) (func(bool) error, error) {
	return nil, errors.New("cannot sync an unreadable parent directory on this platform")
}
