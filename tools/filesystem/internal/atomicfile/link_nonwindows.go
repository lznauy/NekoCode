//go:build !windows

package atomicfile

import (
	"errors"
	"os"
)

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
