//go:build linux

package impl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// maskDenyReadPaths hides configured DenyRead directories and files inside the
// staging root while honoring AllowRead exceptions:
//
//   - If an AllowRead entry equals or is an ancestor of a DenyRead entry, that
//     DenyRead entry is skipped (allowing explicit opt-out of default masks).
//   - Existing DenyRead directories are shadowed with empty read-only tmpfs.
//   - Existing DenyRead regular files are shadowed with a 0-byte read-only file.
//   - AllowRead subpaths under a shadowed DenyRead directory are re-bound
//     read-only via openat2(RESOLVE_NO_SYMLINKS) before sealing the tmpfs.
//   - Non-existent DenyRead targets are ignored without materializing host stubs.
func maskDenyReadPaths(stagingRoot string, profile Profile) error {
	if len(profile.DenyRead) == 0 {
		return nil
	}
	const tmpfsFlags = unix.MS_NODEV | unix.MS_NOSUID | unix.MS_NOEXEC

	allowPaths := normalizeAbsolutePaths(profile.Workspace, profile.AllowRead)
	denyPaths := normalizeAbsolutePaths(profile.Workspace, profile.DenyRead)

	// Sort shallowest paths first so parent masks apply before nested ones.
	sort.Slice(denyPaths, func(i, j int) bool {
		di, dj := pathDepth(denyPaths[i]), pathDepth(denyPaths[j])
		if di != dj {
			return di < dj
		}
		return denyPaths[i] < denyPaths[j]
	})

	var maskedDirs []string
	seenTargets := map[string]struct{}{}
	createdEmptyMask := false

	maskOne := func(hostPath string) error {
		hostPath = filepath.Clean(hostPath)
		if hostPath == "/" {
			return fmt.Errorf("deny_read cannot hide filesystem root")
		}
		if _, done := seenTargets[hostPath]; done {
			return nil
		}
		if isPathCoveredByAny(hostPath, allowPaths) {
			return nil
		}
		// Never shadow the workspace root itself; chdir would fail.
		if profile.Workspace != "" && isPathCoveredBy(profile.Workspace, hostPath) {
			return nil
		}
		info, err := os.Lstat(hostPath)
		if err != nil {
			if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
				return nil
			}
			return fmt.Errorf("stat deny_read %s: %w", hostPath, err)
		}
		seenTargets[hostPath] = struct{}{}

		// If the host path is a symlink, shadow its resolved target too so
		// accessing the real file via another path cannot bypass the mask.
		if info.Mode()&os.ModeSymlink != 0 {
			if resolved, err := filepath.EvalSymlinks(hostPath); err == nil && resolved != hostPath {
				resolved = filepath.Clean(resolved)
				if resolved != "/" && !isPathCoveredByAny(resolved, allowPaths) && (profile.Workspace == "" || !isPathCoveredBy(profile.Workspace, resolved)) {
					if rInfo, statErr := os.Lstat(resolved); statErr == nil {
						if err := applyReadMask(stagingRoot, resolved, rInfo, tmpfsFlags, &maskedDirs, &createdEmptyMask); err != nil {
							return err
						}
						seenTargets[resolved] = struct{}{}
					}
				}
			}
			// Mask the symlink target entry in the staged tree only when it is
			// reachable inside the staged root and not already masked above.
			return maskSymlinkEntry(stagingRoot, hostPath, &createdEmptyMask)
		}
		return applyReadMask(stagingRoot, hostPath, info, tmpfsFlags, &maskedDirs, &createdEmptyMask)
	}

	for _, dp := range denyPaths {
		if err := maskOne(dp); err != nil {
			return err
		}
	}

	// Unlink the temporary empty source file after bind-mounting so it does not
	// remain visible at "/" after pivot_root; active bind mounts retain it.
	if createdEmptyMask {
		_ = os.Remove(filepath.Join(stagingRoot, ".nekocode-empty-ro"))
	}

	// Re-open AllowRead subpaths that live strictly beneath a masked directory.
	sort.Slice(allowPaths, func(i, j int) bool {
		di, dj := pathDepth(allowPaths[i]), pathDepth(allowPaths[j])
		if di != dj {
			return di < dj
		}
		return allowPaths[i] < allowPaths[j]
	})
	for _, ap := range allowPaths {
		if !isStrictDescendantOfAny(ap, maskedDirs) {
			continue
		}
		if err := reopenAllowedReadPath(stagingRoot, ap); err != nil {
			return fmt.Errorf("reopen allow_read %s: %w", ap, err)
		}
	}

	// Seal all masked tmpfs overlays read-only.
	for _, dir := range maskedDirs {
		dst := filepath.Join(stagingRoot, dir)
		if err := unix.Mount("", dst, "", unix.MS_REMOUNT|unix.MS_RDONLY|tmpfsFlags, ""); err != nil {
			return fmt.Errorf("seal deny_read %s: %w", dir, err)
		}
	}
	return nil
}

func applyReadMask(stagingRoot, hostPath string, info os.FileInfo, tmpfsFlags uintptr, maskedDirs *[]string, createdEmptyMask *bool) error {
	dst := filepath.Join(stagingRoot, hostPath)
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return fmt.Errorf("prepare deny_read dir %s: %w", hostPath, err)
		}
		if err := unix.Mount("tmpfs", dst, "tmpfs", tmpfsFlags, "mode=0700,size=1m"); err != nil {
			return fmt.Errorf("mask deny_read dir %s: %w", hostPath, err)
		}
		*maskedDirs = append(*maskedDirs, hostPath)
		return nil
	}
	if info.Mode().IsRegular() {
		// The target file already exists inside the staged read-only host bind.
		if _, err := os.Lstat(dst); err != nil {
			return nil
		}
		return bindEmptyFileReadOnly(stagingRoot, dst, createdEmptyMask)
	}
	return nil
}

func maskSymlinkEntry(stagingRoot, hostPath string, createdEmptyMask *bool) error {
	dst := filepath.Join(stagingRoot, hostPath)
	// mount(2) follows symlinks on target; only bind if the symlink target is
	// reachable as a regular file inside the staged tree.
	dstInfo, err := os.Stat(dst)
	if err != nil || !dstInfo.Mode().IsRegular() {
		return nil
	}
	return bindEmptyFileReadOnly(stagingRoot, dst, createdEmptyMask)
}

// bindEmptyFileReadOnly shadows dst with a 0-byte regular file created on the
// disposable staging tmpfs, then marks the bind mount read-only. Unlike binding
// the /dev/null character device, writes fail with EROFS instead of silently
// succeeding, and reads still return empty without leaking host bytes.
func bindEmptyFileReadOnly(stagingRoot, dst string, createdEmptyMask *bool) error {
	emptyFile := filepath.Join(stagingRoot, ".nekocode-empty-ro")
	f, err := os.OpenFile(emptyFile, os.O_CREATE|os.O_RDONLY, 0o444)
	if err != nil {
		return fmt.Errorf("create empty mask file: %w", err)
	}
	_ = f.Close()
	*createdEmptyMask = true
	if err := unix.Mount(emptyFile, dst, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("mask file %s: %w", dst, err)
	}
	err = unix.MountSetattr(unix.AT_FDCWD, dst, 0, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
	if err == nil {
		return nil
	}
	if err != unix.ENOSYS && err != unix.EINVAL {
		return err
	}
	return unix.Mount("", dst, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, "")
}

func reopenAllowedReadPath(stagingRoot, hostPath string) error {
	origPath := filepath.Clean(hostPath)
	if _, err := os.Lstat(origPath); err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
	// Resolve symlinks in both the leaf and any host ancestor directories (e.g.
	// /home -> /mnt/home) so Openat2(RESOLVE_NO_SYMLINKS) pins the real target
	// without failing with ELOOP on symlinked host parent paths.
	resolved, err := filepath.EvalSymlinks(origPath)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
	srcPath := filepath.Clean(resolved)
	info, err := os.Lstat(srcPath)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
	dst := filepath.Join(stagingRoot, origPath)
	if info.IsDir() {
		fd, err := unix.Openat2(unix.AT_FDCWD, srcPath, &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_NO_SYMLINKS,
		})
		if err != nil {
			return err
		}
		defer func() { _ = unix.Close(fd) }()
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		if err := unix.Mount(fmt.Sprintf("/proc/self/fd/%d", fd), dst, "", unix.MS_BIND, ""); err != nil {
			return err
		}
		err = unix.MountSetattr(unix.AT_FDCWD, dst, 0, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
		if err == nil {
			return nil
		}
		if err != unix.ENOSYS && err != unix.EINVAL {
			return err
		}
		return unix.Mount("", dst, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, "")
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, srcPath, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o400)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := unix.Mount(fmt.Sprintf("/proc/self/fd/%d", fd), dst, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	err = unix.MountSetattr(unix.AT_FDCWD, dst, 0, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY})
	if err == nil {
		return nil
	}
	if err != unix.ENOSYS && err != unix.EINVAL {
		return err
	}
	return unix.Mount("", dst, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, "")
}

func normalizeAbsolutePaths(workspace string, paths []string) []string {
	cleaned := cleanPathsRelativeTo(workspace, paths)
	out := make([]string, 0, len(cleaned))
	for _, p := range cleaned {
		if abs, err := filepath.Abs(p); err == nil {
			out = append(out, filepath.Clean(abs))
		}
	}
	return out
}

func pathDepth(p string) int {
	return strings.Count(filepath.Clean(p), string(filepath.Separator))
}

func isPathCoveredBy(path, ancestor string) bool {
	path = filepath.Clean(path)
	ancestor = filepath.Clean(ancestor)
	if path == ancestor {
		return true
	}
	if ancestor == "/" {
		return strings.HasPrefix(path, "/")
	}
	return strings.HasPrefix(path, ancestor+string(filepath.Separator))
}

func isPathCoveredByAny(path string, ancestors []string) bool {
	for _, anc := range ancestors {
		if isPathCoveredBy(path, anc) {
			return true
		}
	}
	return false
}

func isStrictDescendantOfAny(path string, parents []string) bool {
	path = filepath.Clean(path)
	for _, parent := range parents {
		parent = filepath.Clean(parent)
		if path != parent && isPathCoveredBy(path, parent) {
			return true
		}
	}
	return false
}
