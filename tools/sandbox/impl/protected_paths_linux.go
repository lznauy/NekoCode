//go:build linux

package impl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// On Linux, only existing targets are bind-mounted read-only; missing paths
// are never created as placeholder mounts on the host filesystem.
func protectWorkspaceSensitivePaths(stagingRoot string, profile Profile) error {
	if profile.Inspect || profile.AllowProtectedWorkspaceWrites {
		return nil
	}
	var roots []string
	if profile.Mode != ModeReadOnly && profile.Workspace != "" {
		roots = append(roots, profile.Workspace)
	}
	roots = append(roots, profile.WritePaths...)
	seen := make(map[string]struct{}, len(roots))
	for _, hostRoot := range roots {
		cleanRoot := filepath.Clean(hostRoot)
		if cleanRoot == "" || cleanRoot == "." || cleanRoot == "/" {
			continue
		}
		if _, dup := seen[cleanRoot]; dup {
			continue
		}
		seen[cleanRoot] = struct{}{}
		if err := protectWritableRoot(stagingRoot, cleanRoot, profile.AllowGitConfig); err != nil {
			return err
		}
	}
	return nil
}

func protectWritableRoot(stagingRoot, hostRoot string, allowGitConfig bool) error {
	stagedRoot := filepath.Join(stagingRoot, hostRoot)
	for _, rel := range protectedWorkspaceDirs {
		if err := lockProtectedTarget(stagedRoot, rel, true); err != nil {
			return err
		}
	}
	for _, rel := range protectedWorkspaceFiles {
		if allowGitConfig && rel == ".git/config" {
			continue
		}
		if err := lockProtectedTarget(stagedRoot, rel, false); err != nil {
			return err
		}
	}
	// In Git worktrees/submodules, ".git" is a regular pointer file ("gitdir: ...").
	// Lock it read-only when regular so a command cannot redirect gitdir to a
	// crafted hooks/config tree; normal repositories have a directory ".git" and
	// are untouched here.
	if err := lockProtectedTarget(stagedRoot, ".git", false); err != nil {
		return err
	}
	// Also lock nested high-risk targets inside monorepo subdirectories
	// (bounded depth & directory budget; no external tools required).
	nestedDirs, nestedFiles := discoverNestedProtectedPaths(stagedRoot, allowGitConfig)
	for _, rel := range nestedDirs {
		if err := lockProtectedTarget(stagedRoot, rel, true); err != nil {
			return err
		}
	}
	for _, rel := range nestedFiles {
		if err := lockProtectedTarget(stagedRoot, rel, false); err != nil {
			return err
		}
	}
	return nil
}

func lockProtectedTarget(stagedRoot, rel string, wantDir bool) error {
	candidate := filepath.Join(stagedRoot, rel)
	info, err := os.Lstat(candidate)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return fmt.Errorf("stat protected path %s: %w", rel, err)
	}
	target := candidate
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return nil
		}
		// Only follow symlinks that stay inside the same staged writable root.
		relResolved, err := filepath.Rel(stagedRoot, resolved)
		if err != nil || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) {
			return nil
		}
		resolvedInfo, err := os.Lstat(resolved)
		if err != nil {
			return nil
		}
		info = resolvedInfo
		target = resolved
	}
	if wantDir {
		if !info.IsDir() {
			return nil
		}
	} else if !info.Mode().IsRegular() {
		return nil
	}
	if err := bindReadOnlyInPlace(target); err != nil {
		return fmt.Errorf("protect %s read-only: %w", rel, err)
	}
	return nil
}

func bindReadOnlyInPlace(target string) error {
	// Resolve any symlink in ancestor staging/host path components (the leaf
	// itself was already verified non-symlink by Lstat in lockProtectedTarget)
	// so Openat2(RESOLVE_NO_SYMLINKS) does not fail with ELOOP.
	if canonical, err := filepath.EvalSymlinks(target); err == nil {
		target = filepath.Clean(canonical)
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, target, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	src := fmt.Sprintf("/proc/self/fd/%d", fd)
	if err := unix.Mount(src, target, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	// Prefer mount_setattr so existing locked mount flags (nodev, nosuid,
	// noatime) on the parent filesystem are preserved inside user namespaces.
	err = unix.MountSetattr(unix.AT_FDCWD, target, 0, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
	if err == nil {
		return nil
	}
	if err != unix.ENOSYS && err != unix.EINVAL {
		return err
	}
	return unix.Mount("", target, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, "")
}
