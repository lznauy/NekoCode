package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// RunWithTempHome isolates direct go test runs, including temporary tool
// outputs. Keep the working directories created by t.TempDir outside HOME.
func RunWithTempHome(m *testing.M) {
	root, err := os.MkdirTemp("", "neko-")
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := os.RemoveAll(root); err != nil {
			panic(err)
		}
	}()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		panic(err)
	}
	for key, value := range map[string]string{
		"HOME": home, "USERPROFILE": home,
		"TMPDIR": root, "TMP": root, "TEMP": root,
	} {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
	m.Run()
}
