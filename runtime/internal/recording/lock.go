package recording

import (
	"os"
	"path/filepath"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

// JournalSettled reports whether the snapshot can be cached before reading
// it. Writers acquire the lease before creating a journal and never reuse it.
func JournalSettled(path string) bool {
	f, err := fs.OpenRegularFile(filepath.Join(filepath.Dir(path), ".active.lock"))
	if err != nil {
		return os.IsNotExist(err)
	}
	defer cleanup.Close(f)
	ok, err := filelock.TryShared(f)
	return err == nil && ok
}

func lockRun(dir string) (*os.File, bool, error) {
	f, err := openRunLock(filepath.Join(dir, ".active.lock"))
	if err != nil {
		return nil, false, err
	}
	ok, err := filelock.TryLock(f)
	if err != nil || !ok {
		_ = f.Close()
		return nil, ok, err
	}
	return f, true, nil
}
