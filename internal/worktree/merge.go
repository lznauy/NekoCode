package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

// Git's -z raw diff gives us names and both immutable blobs without parsing
// user-controlled patch text. A rename always moves as a unit.
type fileVersion struct{ name, mode, oid string }
type fileChange struct {
	before, after fileVersion
	blocked       bool
	checkoutOID   string // Exact bytes to recheck after merging a divergent preimage.
}
type fileChanges []fileChange

func parseChanges(raw []byte, regularOnly bool) (fileChanges, error) {
	var files fileChanges
	for len(raw) != 0 {
		header, rest, ok := bytes.Cut(raw, []byte{0})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 5 || !strings.HasPrefix(fields[0], ":") {
			return nil, errors.New("invalid raw worktree diff")
		}
		from, rest, ok := bytes.Cut(rest, []byte{0})
		to := from
		if strings.HasPrefix(fields[4], "R") {
			to, rest, ok = bytes.Cut(rest, []byte{0})
		}
		if !ok {
			return nil, errors.New("missing worktree diff path")
		}
		raw = rest
		c := fileChange{
			before: fileVersion{string(from), fields[0][1:], fields[2]},
			after:  fileVersion{string(to), fields[1], fields[3]},
		}
		for _, v := range []fileVersion{c.before, c.after} {
			p := filepath.FromSlash(v.name)
			if !filepath.IsLocal(p) || p == "." || filepath.Clean(p) != p {
				return nil, fmt.Errorf("invalid worktree diff path %q", v.name)
			}
			if regularOnly && v.mode != "000000" && v.mode != "100644" && v.mode != "100755" {
				return nil, fmt.Errorf("checkpoint does not support worktree path %q with mode %s", v.name, v.mode)
			}
		}
		files = append(files, c)
	}
	return files, nil
}

func (files fileChanges) paths(root string) []string {
	var paths []string
	for _, c := range files {
		if c.blocked {
			continue
		}
		paths = append(paths, filepath.Join(root, c.before.name))
		if c.after.name != c.before.name {
			paths = append(paths, filepath.Join(root, c.after.name))
		}
	}
	return paths
}

// A non-directory ancestor cannot be resolved by the workspace lock or
// permission checker. Exclude the entire file pair from both writes and locks.
// If the patch itself changes a file into a directory or vice versa, never
// apply the deletion separately from its blocked replacement.
func (files fileChanges) markPathCollisions(root string) {
	names := make(map[string]int, len(files))
	for i, c := range files {
		names[c.before.name], names[c.after.name] = i, i
	}
	for name, i := range names {
		dir := filepath.Dir(filepath.FromSlash(name))
		if dir == "." {
			continue
		}
		for p := dir; p != "."; p = filepath.Dir(p) {
			if j, ok := names[filepath.ToSlash(p)]; ok {
				files[i].blocked, files[j].blocked = true, true
			}
		}
		if _, err := os.Lstat(filepath.Join(root, name)); errors.Is(err, syscall.ENOTDIR) {
			files[i].blocked = true
		}
	}
}

// Protect both sides of local path changes. A task must not automatically
// remove a draft or restore a path the parent had already deleted or moved.
func (l *Lease) protectLocalChanges(ctx context.Context, files fileChanges) error {
	paths := make(map[string]int)
	for i, c := range files {
		if c.before.mode == "000000" || c.after.mode == "000000" || c.before.name != c.after.name {
			paths[c.before.name], paths[c.after.name] = i, i
		}
	}
	if len(paths) == 0 {
		return nil
	}
	if !validBase.MatchString(l.Info.SourceHead) {
		return errors.New("invalid snapshot source HEAD")
	}
	data, err := git(ctx, l.Info.Repository, nil, nil, "diff", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--name-only", "--diff-filter=ADMT", "-z", l.Info.SourceHead, l.Info.Base, "--")
	if err != nil {
		return err
	}
	for name := range bytes.SplitSeq(data, []byte{0}) {
		if i, ok := paths[string(name)]; ok {
			files[i].blocked = true
		}
	}
	return nil
}

// prepareIntegration runs with the parent paths reserved. Git apply can relocate
// a hunk to an unrelated block of identical context. Only reuse the original
// patch when the parent still matches its preimage, including rename sources.
func (l *Lease) prepareIntegration(ctx context.Context, files fileChanges, patch []byte, partial, reverse bool) ([]byte, fileChanges, []string, error) {
	if partial && l.Info.Snapshot {
		if err := l.protectLocalChanges(ctx, files); err != nil {
			return nil, nil, nil, err
		}
	}
	dir, err := os.MkdirTemp(l.dir, "integration-")
	if err != nil {
		return nil, nil, nil, err
	}
	defer cleanup.RemoveAll(dir)
	repo, err := openGit(ctx, l.Info.Repository)
	if err != nil {
		return nil, nil, nil, err
	}
	// Keep parent edits and merged blobs out of the repository's object store.
	objects := filepath.Join(dir, "objects")
	if err := os.Mkdir(objects, 0700); err != nil {
		return nil, nil, nil, err
	}
	repo.env = append(repo.env, "GIT_OBJECT_DIRECTORY="+objects,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+strconv.Quote(filepath.Join(l.Info.CommonDir, "objects")),
		"GIT_INDEX_FILE="+filepath.Join(dir, "index"))
	var ready fileChanges
	var skipped []string
	rebuild := false
	for _, c := range files {
		if reverse {
			c.before, c.after = c.after, c.before
		}
		next, err := repo.mergeChange(ctx, l.Info.Repository, dir, c)
		if errors.Is(err, ErrApplyCheck) {
			skipped = append(skipped, c.before.name)
			if c.before.name != c.after.name {
				skipped = append(skipped, c.after.name)
			}
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		rebuild = rebuild || next.before != c.before || next.after != c.after
		ready = append(ready, next)
	}
	if len(skipped) != 0 && (!partial || len(ready) == 0) {
		return nil, nil, nil, conflictError(skipped)
	}
	if rebuild || len(skipped) != 0 {
		patch, err = repo.integrationPatch(ctx, ready)
		if err != nil {
			return nil, nil, nil, err
		}
		reverse = false // The regenerated diff is already in the desired direction.
	}
	if err := l.checkPatch(ctx, patch, reverse); err != nil {
		return nil, nil, nil, err
	}
	return patch, ready, skipped, nil
}

func conflictError(names []string) error {
	return fmt.Errorf("%w: conflicting paths %q", ErrApplyCheck, names)
}

// A false result without an error means only the contents diverged and a
// text merge may be possible. Never follow a redirected parent directory.
func (c fileChange) matchesParent(ctx context.Context, root string) (bool, error) {
	if c.blocked {
		return false, ErrApplyCheck
	}
	old, next := c.before, c.after
	if old.mode == "000000" || old.name != next.name {
		_, err := os.Lstat(filepath.Join(root, next.name))
		if err == nil {
			return false, ErrApplyCheck
		}
		if !os.IsNotExist(err) {
			return false, err
		}
		if old.mode == "000000" {
			return true, nil
		}
	}
	path := filepath.Join(root, old.name)
	dir, err := fs.CanonicalPath(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	if dir != filepath.Dir(path) {
		return false, ErrApplyCheck
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, ErrApplyCheck
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return false, ErrApplyCheck
	}
	got, err := blobEntry(ctx, path, info, len(old.oid))
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(got, old.mode+" blob ") {
		return false, ErrApplyCheck
	}
	if c.checkoutOID != "" {
		old.oid = c.checkoutOID
	}
	return got == old.mode+" blob "+old.oid, nil
}

// Git can consider byte-distinct working files identical. Check that the
// path's checkout conversion reproduces the bytes on disk. Hash the output
// directly since a small patch can refer to a large file.
func (repo *gitRepo) checkCheckout(ctx context.Context, name, oid, rawOID string, size int64) error {
	h := blobHash(size, len(rawOID))
	cmd := repo.command(ctx, []string{"cat-file", "--filters", "--path=" + name, oid}, nil, nil)
	cmd.Stdout = h
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("checking checkout conversion of %q: %w", name, err)
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != rawOID {
		return ErrApplyCheck
	}
	return nil
}

func (repo *gitRepo) mergeChange(ctx context.Context, root, dir string, c fileChange) (fileChange, error) {
	same, err := c.matchesParent(ctx, root)
	if err != nil {
		return c, err
	}
	old, next := c.before, c.after
	if !strings.HasPrefix(old.mode, "100") {
		if !same {
			return c, ErrApplyCheck
		}
		return c, nil
	}
	if same {
		info, err := os.Lstat(filepath.Join(root, old.name))
		if err != nil {
			return c, err
		}
		return c, repo.checkCheckout(ctx, old.name, old.oid, old.oid, info.Size())
	}
	parent, err := fs.ReadRegularFileInRoot(ctx, root, filepath.FromSlash(old.name), MaxPatchBytes)
	if errors.Is(err, fs.ErrFileTooLarge) {
		return c, ErrApplyCheck
	}
	if err != nil {
		return c, err
	}
	// Preserve the byte-exact preimage for the last check after capture.
	// Only the isolated object directory receives the normalized parent.
	raw := blobHash(int64(len(parent)), len(old.oid))
	raw.Write(parent)
	c.checkoutOID = fmt.Sprintf("%x", raw.Sum(nil))
	// During this scratch hash only, let the round-trip check below turn
	// irreversible conversions into a file conflict instead of aborting the batch.
	clean, err := repo.run(ctx, []string{"-c", "core.safecrlf=warn", "hash-object", "-w", "--path=" + old.name, "--stdin"}, parent, nil)
	if err != nil {
		return c, err
	}
	c.before.oid = string(bytes.TrimSpace(clean))
	if err := repo.checkCheckout(ctx, old.name, c.before.oid, c.checkoutOID, int64(len(parent))); err != nil {
		return c, err
	}
	if c.before.oid != c.checkoutOID {
		normalized, err := repo.run(ctx, []string{"cat-file", "blob", c.before.oid}, nil, nil)
		if err != nil {
			return c, err
		}
		if !bytes.Equal(bytes.ReplaceAll(parent, []byte("\r\n"), []byte("\n")), normalized) {
			return c, ErrApplyCheck
		}
		parent = normalized
	}
	if c.before.oid == old.oid {
		return c, nil
	}
	// Never delete or rename a changed source, or combine divergent modes.
	if old.name != next.name || old.mode != next.mode {
		return c, ErrApplyCheck
	}
	base, err := repo.run(ctx, []string{"cat-file", "blob", old.oid}, nil, nil)
	if err != nil {
		return c, err
	}
	task, err := repo.run(ctx, []string{"cat-file", "blob", next.oid}, nil, nil)
	if err != nil {
		return c, err
	}
	args := []string{"merge-file", "-p"}
	for i, data := range [][]byte{parent, base, task} {
		if bytes.IndexByte(data, 0) >= 0 {
			return c, ErrApplyCheck
		}
		p := filepath.Join(dir, strconv.Itoa(i))
		if err := os.WriteFile(p, data, 0600); err != nil {
			return c, err
		}
		args = append(args, p)
	}
	// merge-file uses only its three inputs, never a configured merge driver.
	merged, err := repo.run(ctx, args, nil, nil)
	if ctx.Err() != nil {
		return c, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() <= 127 {
		return c, ErrApplyCheck
	}
	if err != nil {
		return c, err
	}
	if bytes.Equal(merged, parent) {
		return c, ErrApplyCheck
	}
	id, err := repo.run(ctx, []string{"hash-object", "-w", "--stdin"}, merged, nil)
	if err != nil {
		return c, err
	}
	c.after.oid = string(bytes.TrimSpace(id))
	return c, nil
}

// Re-diff only accepted file pairs. Use an isolated Git index so that binary
// data, unusual names, deletions and modes keep native Git patch semantics.
func (repo *gitRepo) integrationPatch(ctx context.Context, files fileChanges) ([]byte, error) {
	var trees []string
	for _, after := range []bool{false, true} {
		var entries bytes.Buffer
		for _, c := range files {
			v := c.before
			if after {
				v = c.after
			}
			if v.mode != "000000" {
				fmt.Fprintf(&entries, "%s %s\t%s\x00", v.mode, v.oid, v.name)
			}
		}
		if _, err := repo.run(ctx, []string{"read-tree", "--empty"}, nil, nil); err != nil {
			return nil, err
		}
		if _, err := repo.run(ctx, []string{"update-index", "-z", "--index-info"}, entries.Bytes(), nil); err != nil {
			return nil, err
		}
		tree, err := repo.output(ctx, "write-tree")
		if err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return repo.run(ctx, []string{"diff", "--binary", "--no-renames", "--no-color", "--no-relative", "--no-ext-diff", "--no-textconv", "--unified=3", "--src-prefix=a/", "--dst-prefix=b/", trees[0], trees[1], "--"}, nil, nil)
}
