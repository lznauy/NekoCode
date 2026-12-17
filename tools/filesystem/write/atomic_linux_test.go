//go:build linux

package write

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"nekocode/internal/testutil"
	"nekocode/tools/filesystem/internal/atomicfile"
	fstestutil "nekocode/tools/filesystem/testutil"
)

// Limit only the child so the test runner can still write its own logs.
func TestFailedWriteKeepsPreviousContents(t *testing.T) {
	if root := os.Getenv("NEKOCODE_TEST_LIMITED_WRITE"); root != "" {
		syscall.Umask(0077)
		write := func(name, content string) error {
			_, err := new(WriteTool).Execute(fstestutil.Context(root), map[string]any{"path": filepath.Join(root, name), "content": content})
			return err
		}
		for _, name := range []string{"nested/new", "script"} {
			if err := write(name, "small"); err != nil {
				t.Fatal(err)
			}
		}
		signal.Ignore(syscall.SIGXFSZ)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 64, Max: 64}); err != nil {
			t.Fatal(err)
		}
		paths := []string{"settings"}
		if os.Geteuid() != 0 {
			paths = append(paths, "read-only/settings")
		}
		for _, name := range paths {
			if err := write(name, strings.Repeat("a", 256)); !errors.Is(err, syscall.EFBIG) {
				t.Fatalf("%s: expected a file size limit error, got %v", name, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(data) != "original" {
				t.Fatalf("%s: failed write left %q, %v", name, data, err)
			}
		}
		return
	}
	root := t.TempDir()
	path := filepath.Join(root, "settings")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "script")
	if err := os.WriteFile(script, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0751); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "read-only")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	child := exec.Command(os.Args[0], "-test.run=^TestFailedWriteKeepsPreviousContents$")
	child.Env = append(os.Environ(), "NEKOCODE_TEST_LIMITED_WRITE="+root)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("child: %v: %s", err, out)
	}
	for name, want := range map[string]os.FileMode{"nested/new": 0600, "script": 0751} {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s permission bits %o, want %o", name, got, want)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("original lost: %q (%v)", data, err)
	}
}

func TestWritePreservesExtendedFileMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(path, []byte("original"), 0640); err != nil {
		t.Fatal(err)
	}
	const key = "user.nekocode-test"
	if err := syscall.Setxattr(path, key, []byte("metadata"), 0); errors.Is(err, syscall.ENOTSUP) {
		t.Skip("filesystem lacks extended attribute support")
	} else if err != nil {
		t.Fatal(err)
	}
	var before, after syscall.Stat_t
	if err := syscall.Stat(path, &before); err != nil {
		t.Fatal(err)
	}
	beforeFile, err := atomicfile.Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Write(path, []byte("changed"), beforeFile); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(path, &after); err != nil || before.Uid != after.Uid || before.Gid != after.Gid || before.Mode != after.Mode {
		t.Fatalf("owner/group/mode: before %d:%d/%o, after %d:%d/%o, %v", before.Uid, before.Gid, before.Mode, after.Uid, after.Gid, after.Mode, err)
	}
	var buf [32]byte
	n, err := syscall.Getxattr(path, key, buf[:])
	if err != nil || string(buf[:n]) != "metadata" {
		t.Fatalf("metadata was not preserved: %v", err)
	}
}

func TestWritePreservesPOSIXAccessACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	// Linux POSIX ACL xattrs contain a version followed by tagged entries.
	// Include a named user so the ACL cannot be represented by mode alone.
	const key = "system.posix_acl_access"
	const noID = ^uint32(0)
	entries := []struct {
		tag, permissions uint16
		id               uint32
	}{{1, 6, noID}, {2, 4, uint32(os.Getuid())}, {4, 0, noID}, {16, 4, noID}, {32, 0, noID}}
	want := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range entries {
		want = binary.LittleEndian.AppendUint16(want, entry.tag)
		want = binary.LittleEndian.AppendUint16(want, entry.permissions)
		want = binary.LittleEndian.AppendUint32(want, entry.id)
	}
	if err := syscall.Setxattr(path, key, want, 0); errors.Is(err, syscall.ENOTSUP) {
		t.Skip("filesystem lacks POSIX ACL support")
	} else if err != nil {
		t.Fatal(err)
	}
	beforeFile, err := atomicfile.Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Write(path, []byte("changed"), beforeFile); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	n, err := syscall.Getxattr(path, key, got)
	if err != nil || !bytes.Equal(got[:n], want) {
		t.Fatalf("ACL was not preserved: %v", err)
	}
}

func TestWritePreservesBackupExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, f.Close)
	const nodump = 0x40 // FS_NODUMP_FL in linux/fs.h
	flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err != nil {
		t.Skipf("inode flags unavailable: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, flags|nodump); err != nil {
		t.Skipf("filesystem does not support nodump: %v", err)
	}
	beforeFile, err := atomicfile.Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Write(path, []byte("new"), beforeFile); err != nil {
		t.Fatal(err)
	}
	out, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, out.Close)
	flags, err = unix.IoctlGetInt(int(out.Fd()), unix.FS_IOC_GETFLAGS)
	if err != nil || flags&nodump == 0 {
		t.Fatalf("backup exclusion lost: flags=%x, err=%v", flags, err)
	}
}

func TestWriteExistingFileInReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "settings")
	if err := os.WriteFile(path, []byte("old contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	for _, want := range []string{"short", "longer replacement", ""} {
		_, err := new(WriteTool).Execute(fstestutil.Context(dir), map[string]any{"path": path, "content": want})
		if err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("read back %q, %v; want %q", data, err, want)
		}
	}
}

func TestPublishInWriteTraverseOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory read permission")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	for _, value := range []string{"new", "overwritten"} {
		if _, err := new(WriteTool).Execute(fstestutil.Context(dir), map[string]any{"path": path, "content": value}); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != value {
			t.Fatalf("%q, %v; want %q", data, err, value)
		}
	}
}

func TestWriteSingleFileBindMount(t *testing.T) {
	const childRoot = "NEKOCODE_TEST_BIND_MOUNT_ROOT"
	if dir := os.Getenv(childRoot); dir != "" {
		// Keep every mount operation inside this subprocess's private namespace.
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); errors.Is(err, os.ErrPermission) {
			t.Skipf("cannot make private mount namespace: %v", err)
		} else if err != nil {
			t.Fatal(err)
		}
		file, target := filepath.Join(dir, "source"), filepath.Join(dir, "target")
		if err := unix.Mount(file, target, "", unix.MS_BIND, ""); errors.Is(err, os.ErrPermission) {
			t.Skipf("bind mounts unavailable in private namespace: %v", err)
		} else if err != nil {
			t.Fatal(err)
		}
		_, err := new(WriteTool).Execute(fstestutil.Context(dir), map[string]any{"path": target, "content": "mount updated"})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	for _, name := range []string{"source", "target"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	child := exec.Command(os.Args[0], "-test.v", "-test.run=^TestWriteSingleFileBindMount$")
	child.Env = append(os.Environ(), childRoot+"="+dir)
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	out, err := child.CombinedOutput()
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EINVAL) {
		t.Skipf("private user/mount namespaces unavailable: %v", err)
	}
	if err != nil {
		t.Fatalf("isolated bind mount: %v\n%s", err, out)
	}
	if bytes.Contains(out, []byte("--- SKIP: TestWriteSingleFileBindMount")) {
		t.Skipf("private mount unavailable: %s", out)
	}
	for name, want := range map[string]string{"source": "mount updated", "target": "target"} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", name, data, err, want)
		}
	}
}

func TestWriteGroupSharedFile(t *testing.T) {
	const fixture = "NEKOCODE_TEST_GROUP_SHARED_WRITE"
	if dir := os.Getenv(fixture); dir != "" {
		if err := syscall.Setuid(1); errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL) {
			t.Skipf("second test UID unavailable: %v", err)
		} else if err != nil {
			t.Fatal(err)
		}
		rewrite := func(name string) error {
			_, err := new(WriteTool).Execute(fstestutil.Context(dir), map[string]any{
				"path": filepath.Join(dir, name), "content": "changed",
			})
			return err
		}
		if err := rewrite("shared"); err != nil {
			t.Fatal(err)
		}
		if err := rewrite("linked"); err == nil {
			t.Fatal("replaced a multiply linked file")
		}
		for _, name := range []string{"read-only", "setgid"} {
			if err := rewrite(name); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("%s write returned %v", name, err)
			}
		}
		return
	}

	// The second UID must be able to traverse every parent. The test runner's
	// private TMPDIR is inaccessible to it, so share only this 0770 fixture.
	dir, err := os.MkdirTemp("/tmp", "nekocode-group-write-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Check(t, os.RemoveAll(dir)) })
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"shared": 0660, "linked": 0660, "read-only": 0440, "setgid": os.ModeSetgid | 0770} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("original contents"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, "linked"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "shared")
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{os.Args[0], "-test.v", "-test.run=^TestWriteGroupSharedFile$"}
	if os.Geteuid() != 0 {
		// Map the current user and their subordinate IDs in a private namespace.
		if err := exec.Command("unshare", "--map-root-user", "--map-auto", "true").Run(); err != nil {
			t.Skipf("two test UIDs unavailable: %v", err)
		}
		args = append([]string{"unshare", "--map-root-user", "--map-auto"}, args...)
	}
	child := exec.Command(args[0], args[1:]...)
	child.Env = append(os.Environ(), fixture+"="+dir, "HOME="+dir, "TMPDIR="+dir)
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("group writer: %v\n%s", err, output)
	}
	if bytes.Contains(output, []byte("--- SKIP: TestWriteGroupSharedFile")) {
		t.Skipf("two test UIDs unavailable: %s", output)
	}
	after, err := os.Stat(target)
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0660 {
		t.Fatalf("shared file lost its inode or permissions: %v, %v", after, err)
	}
	for name, want := range map[string]string{"shared": "changed", "linked": "original contents", "alias": "original contents", "read-only": "original contents", "setgid": "original contents"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
}
