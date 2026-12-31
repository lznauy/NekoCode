package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceFilesystemRootAccess(t *testing.T) {
	child := t.TempDir()
	root := filepath.VolumeName(child) + string(filepath.Separator)
	manager := New(root, nil)
	for name, check := range map[string]func(string) (string, Root, bool, error){
		"read": manager.CheckRead, "write": manager.CheckWrite, "lexical read": manager.CheckReadLexical,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, ok, err := check(child); err != nil || !ok {
				t.Fatalf("filesystem root must cover child: ok=%v err=%v", ok, err)
			}
		})
	}
	if insideRoot(child+"-sibling", child) {
		t.Fatal("root must not cover a sibling with the same prefix")
	}
}

func TestWorkspaceReadWriteAccess(t *testing.T) {
	primary := t.TempDir()
	docs := t.TempDir()
	manager := New(primary, []Root{{Path: docs, Access: AccessReadOnly}})

	if _, _, ok, err := manager.CheckRead(filepath.Join(primary, "a.go")); err != nil || !ok {
		t.Fatalf("primary should be readable: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := manager.CheckWrite(filepath.Join(primary, "a.go")); err != nil || !ok {
		t.Fatalf("primary should be writable: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := manager.CheckRead(filepath.Join(docs, "note.md")); err != nil || !ok {
		t.Fatalf("read-only root should be readable: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := manager.CheckWrite(filepath.Join(docs, "note.md")); err != nil || ok {
		t.Fatalf("read-only root should not be writable: ok=%v err=%v", ok, err)
	}

	outside := filepath.Join(t.TempDir(), "evil.txt")
	if _, _, ok, err := manager.CheckRead(outside); err != nil || ok {
		t.Fatalf("outside root should not be readable: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := manager.CheckWrite(outside); err != nil || ok {
		t.Fatalf("outside root should not be writable: ok=%v err=%v", ok, err)
	}
}

func TestWorkspaceAddSessionRootUpgradesAccess(t *testing.T) {
	primary := t.TempDir()
	extra := t.TempDir()
	manager := New(primary, []Root{{Path: extra, Access: AccessReadOnly}})

	if _, err := manager.AddSessionRoot(extra, AccessReadWrite); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := manager.CheckWrite(filepath.Join(extra, "out.txt")); err != nil || !ok {
		t.Fatalf("upgraded root should be writable: ok=%v err=%v", ok, err)
	}
}

func TestWorkspaceExtraReadWriteRoot(t *testing.T) {
	primary := t.TempDir()
	extra := t.TempDir()
	manager := New(primary, []Root{{Path: extra, Access: AccessReadWrite}})

	if _, _, ok, err := manager.CheckWrite(filepath.Join(extra, "cache.txt")); err != nil || !ok {
		t.Fatalf("extra read-write root should be writable: ok=%v err=%v", ok, err)
	}
}

func TestConfigurePreservesSessionRoots(t *testing.T) {
	primary := t.TempDir()
	sessionRoot := t.TempDir()

	manager := New(primary, nil)
	if _, err := manager.AddSessionRoot(sessionRoot, AccessReadOnly); err != nil {
		t.Fatal(err)
	}

	// Simulate a hot reload (ApplyConfig -> reinit -> Configure): the
	// session root added during the session must survive.
	manager.Configure(primary, nil)

	if _, _, ok, err := manager.CheckRead(filepath.Join(sessionRoot, "note.md")); err != nil || !ok {
		t.Fatalf("session root should survive Configure: ok=%v err=%v", ok, err)
	}
}

func TestSessionRootsAreIsolated(t *testing.T) {
	manager := New(t.TempDir(), nil)
	extra := t.TempDir()
	manager.SetSession("one")
	if _, err := manager.AddSessionRoot(extra, AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	manager.SetSession("two")
	if _, _, ok, err := manager.CheckRead(filepath.Join(extra, "note.md")); err != nil || ok {
		t.Fatalf("session root leaked: ok=%v err=%v", ok, err)
	}
	manager.SetSession("one")
	if _, _, ok, err := manager.CheckRead(filepath.Join(extra, "note.md")); err != nil || !ok {
		t.Fatalf("session root was not restored: ok=%v err=%v", ok, err)
	}
	manager.DropSession("one")
	manager.SetSession("one")
	if _, _, ok, err := manager.CheckRead(filepath.Join(extra, "note.md")); err != nil || ok {
		t.Fatalf("dropped session root remained authorized: ok=%v err=%v", ok, err)
	}
}

func TestManagersDoNotShareAuthority(t *testing.T) {
	primary := t.TempDir()
	extra := t.TempDir()
	one := New(primary, nil)
	two := New(primary, nil)
	if _, err := one.AddSessionRoot(extra, AccessReadWrite); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := two.CheckWrite(filepath.Join(extra, "private.txt")); err != nil || ok {
		t.Fatalf("workspace authority leaked between managers: ok=%v err=%v", ok, err)
	}
}

func TestMissingDescendantsDoNotHideAncestorSymlink(t *testing.T) {
	primary, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(primary, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	m := New(primary, nil)
	target := filepath.Join(primary, "link", "missing", "nested", "file.txt")
	resolved, _, allowed, err := m.CheckWrite(target)
	want := filepath.Join(outside, "missing", "nested", "file.txt")
	if err != nil || allowed || resolved != want {
		t.Fatalf("missing descendants hid symlink escape: resolved=%q allowed=%t err=%v want=%q", resolved, allowed, err, want)
	}
}

func TestResolveExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory available")
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	resolved, err := Resolve("~/nekocode-test-file")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "nekocode-test-file")
	if resolved != want {
		t.Fatalf("Resolve(~/) = %q, want %q", resolved, want)
	}
}

func TestScratchReadAliasIsActorScopedReadOnly(t *testing.T) {
	primary := t.TempDir()
	cache := t.TempDir()
	self := filepath.Join(cache, "actor-self")
	other := filepath.Join(cache, "actor-other")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.MkdirAll(self, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(self, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	manager := New(primary, nil)
	manager.private = PrivateFiles{Directories: []string{cache}}
	beforeHash := manager.ConfigurationHash()
	beforeRoots := len(manager.Snapshot())

	alias := "/tmp/.nekocode-actor-self"
	if err := manager.RegisterScratchReadAlias(alias, self); err != nil {
		t.Fatal(err)
	}
	if manager.ConfigurationHash() != beforeHash || len(manager.Snapshot()) != beforeRoots {
		t.Fatal("scratch alias leaked into workspace snapshot or hash")
	}
	resolved, _, ok, err := manager.CheckRead(alias + "/note.txt")
	want := filepath.Join(self, "note.txt")
	if real, e := filepath.EvalSymlinks(self); e == nil {
		want = filepath.Join(real, "note.txt")
	}
	if err != nil || !ok || resolved != want {
		t.Fatalf("self scratch alias should map read-only: resolved=%q want=%q ok=%v err=%v", resolved, want, ok, err)
	}
	if lex, _, ok, err := manager.CheckReadLexical(alias + "/note.txt"); err != nil || !ok || lex != want {
		t.Fatalf("self scratch alias lexical check failed: lex=%q ok=%v err=%v", lex, ok, err)
	}
	// Re-checking the rewritten canonical host path (as file tools do after
	// executor access normalization) must still succeed read-only and reject writes/escapes.
	if rechecked, _, ok, err := manager.CheckRead(resolved); err != nil || !ok || rechecked != want {
		t.Fatalf("rewritten self scratch host path should stay readable: resolved=%q want=%q ok=%v err=%v", rechecked, want, ok, err)
	}
	if lex, _, ok, err := manager.CheckReadLexical(resolved); err != nil || !ok || lex != want {
		t.Fatalf("rewritten self scratch host lexical check failed: lex=%q ok=%v err=%v", lex, ok, err)
	}
	if _, _, ok, _ := manager.CheckWrite(resolved); ok {
		t.Fatal("rewritten self scratch host path must not be writable via file tools")
	}
	// Symlink escape inside scratch must be denied via both alias and host path.
	if _, _, ok, err := manager.CheckRead(alias + "/escape.txt"); err != nil || ok {
		t.Fatalf("symlink escape inside scratch was allowed: ok=%v err=%v", ok, err)
	}
	if _, _, ok, err := manager.CheckRead(filepath.Join(filepath.Dir(want), "escape.txt")); err != nil || ok {
		t.Fatalf("symlink escape via host scratch path was allowed: ok=%v err=%v", ok, err)
	}
	// Writes through the alias remain forbidden.
	if _, _, ok, _ := manager.CheckWrite(alias + "/note.txt"); ok {
		t.Fatal("self scratch alias must not be writable via file tools")
	}
	// Sibling actor alias and direct host path remain blocked.
	if _, _, ok, _ := manager.CheckRead("/tmp/.nekocode-actor-other/secret.txt"); ok {
		t.Fatal("sibling scratch alias should stay blocked")
	}
	if _, _, ok, err := manager.CheckRead(filepath.Join(other, "secret.txt")); err == nil || ok {
		t.Fatalf("sibling host scratch should stay blocked: ok=%v err=%v", ok, err)
	}
}
