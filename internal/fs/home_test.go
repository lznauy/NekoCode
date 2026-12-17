package fs

import (
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestInvalidHomeCannotResolveIntoWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("tests Unix HOME resolution")
	}
	for _, home := range []string{"", "relative"} {
		t.Setenv("HOME", home)
		if _, err := UserHomeDir(); err == nil {
			t.Fatal("accepted invalid HOME", home)
		}
		account, err := user.Current()
		if err == nil && filepath.IsAbs(account.HomeDir) && NekocodeHome() != filepath.Join(account.HomeDir, ".nekocode") {
			t.Fatal("unexpected state directory", NekocodeHome())
		}
	}
}

func TestNekocodeDirsAtPinsProjectBeforeUser(t *testing.T) {
	root := t.TempDir()
	t.Chdir(t.TempDir())
	project := filepath.Join(root, ".nekocode", "skills")
	personal := filepath.Join(NekocodeHome(), "skills")
	if got := NekocodeDirsAt(root, "skills"); !slices.Equal(got, []string{project, personal}) {
		t.Fatalf("skill discovery paths = %q", got)
	}
	if got := NekocodeDirsAt("", "skills"); !slices.Equal(got, []string{personal}) {
		t.Fatalf("empty root used the working directory: %q", got)
	}
}
