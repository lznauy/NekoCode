package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"nekocode/internal/cleanup"
)

// A repository-wide private ref keeps the baseline reachable by Git GC.
// Include both session and task identity; this never advances a user branch.
func (l *Lease) snapshotBaseRef() string {
	return "refs/nekocode/snapshots/" + filepath.Base(filepath.Dir(l.dir)) + "/" + filepath.Base(l.dir)
}

func (l *Lease) snapshotRefExists(ctx context.Context) (bool, error) {
	_, err := git(ctx, l.Info.Repository, nil, nil, "show-ref", "--verify", "--quiet", l.snapshotBaseRef())
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// Never follow a symbolic ref into a branch. Keep the expected OID check
// even on retry: a replacement ref may now belong to someone else.
func (l *Lease) removeSnapshotRef(ctx context.Context) error {
	_, err := git(ctx, l.Info.Repository, nil, nil, "update-ref", "--no-deref", "-d", l.snapshotBaseRef(), l.Info.Base)
	if err != nil {
		// A crash can leave the manifest in Removing after the ref is already gone.
		if exists, probeErr := l.snapshotRefExists(ctx); probeErr == nil && !exists {
			return nil
		}
	}
	return err
}

type workspaceSnapshot struct {
	base, tree, indexDigest string
	index                   []byte
}

func (l *Lease) captureSnapshot(ctx context.Context, root, cwd, head string) (workspaceSnapshot, error) {
	fail := func(err error) (workspaceSnapshot, error) { return workspaceSnapshot{}, err }
	storage, err := canonical(l.dir)
	if err != nil {
		return fail(err)
	}
	if relative, err := filepath.Rel(root, storage); err != nil || relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fail(fmt.Errorf("snapshot storage is inside the source repository; use shared isolation"))
	}
	if reason := SnapshotIsolationReason(ctx, cwd); reason != "" {
		return fail(fmt.Errorf("cannot snapshot this workspace: %s", reason))
	}
	parentIndexPath, err := output(ctx, root, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return fail(err)
	}
	parentIndex, err := os.ReadFile(parentIndexPath)
	if err != nil && !os.IsNotExist(err) {
		return fail(err)
	}
	f, err := os.CreateTemp(l.dir, "snapshot-index-")
	if err != nil {
		return fail(err)
	}
	indexPath := f.Name()
	if len(parentIndex) > 0 {
		if _, err = f.Write(parentIndex); err != nil {
			_ = f.Close()
			_ = os.Remove(indexPath)
			return fail(err)
		}
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(indexPath)
		return fail(err)
	}
	defer cleanup.Remove(indexPath)
	env := []string{"GIT_INDEX_FILE=" + indexPath}
	if len(parentIndex) == 0 {
		if err = os.Remove(indexPath); err != nil {
			return fail(err)
		}
		if _, err = git(ctx, root, nil, env, "read-tree", "--empty"); err != nil {
			return fail(err)
		}
	}
	// Materialize split indexes while retaining intent-to-add and other index
	// flags. Rebuilding only ls-files entries would lose their staging meaning.
	if _, err = git(ctx, root, nil, env, "update-index", "--no-split-index"); err != nil {
		return fail(err)
	}
	stagedIndex, err := os.ReadFile(indexPath)
	if err != nil {
		return fail(err)
	}
	digest, err := stagedDigest(ctx, root, env)
	if err != nil {
		return fail(err)
	}
	readTree := func() (string, error) {
		raw, err := git(ctx, root, nil, env, "write-tree")
		return string(bytes.TrimSpace(raw)), err
	}
	if _, err = git(ctx, root, nil, env, "add", "--all", "--", "."); err != nil {
		return fail(err)
	}
	// An untracked embedded repository can become a gitlink during add even
	// though the source index had no submodules. Never silently omit its files.
	entries, err := git(ctx, root, nil, env, "ls-files", "--stage", "-v", "-z", "--", ":/")
	if err != nil {
		return fail(err)
	}
	if reason := snapshotIndexReason(entries); reason != "" {
		return fail(fmt.Errorf("cannot snapshot this workspace: %s", reason))
	}
	tree, err := readTree()
	if err != nil {
		return fail(err)
	}
	// Detect changes while scanning, including newly staged/untracked files.
	// Only the final refresh needs a quiet source. The initial scan and
	// creation of each private checkout can proceed concurrently.
	if err = freezeWorkingTreeIndex(ctx, root, env, false); err != nil {
		return fail(err)
	}
	checkTree, err := readTree()
	if err != nil {
		return fail(err)
	}
	checkIndex, err := os.ReadFile(parentIndexPath)
	if err != nil && !os.IsNotExist(err) {
		return fail(err)
	}
	checkHead, err := output(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fail(err)
	}
	if tree != checkTree || !bytes.Equal(parentIndex, checkIndex) || head != checkHead {
		return fail(fmt.Errorf("workspace changed while creating snapshot; retry after the writer settles"))
	}
	identity := []string{"GIT_AUTHOR_NAME=NekoCode", "GIT_AUTHOR_EMAIL=snapshot@nekocode.invalid", "GIT_COMMITTER_NAME=NekoCode", "GIT_COMMITTER_EMAIL=snapshot@nekocode.invalid"}
	raw, err := git(ctx, root, []byte("NekoCode private task snapshot\n"), identity, "commit-tree", tree, "-p", head)
	if err != nil {
		return fail(err)
	}
	return workspaceSnapshot{base: string(bytes.TrimSpace(raw)), tree: tree, index: stagedIndex, indexDigest: digest}, nil
}

func (l *Lease) restoreSnapshot(ctx context.Context, captured workspaceSnapshot) error {
	// Populate the private files, then restore only its index to the parent's
	// staged tree. git status/diff retain the parent's staged/unstaged split.
	if _, err := git(ctx, l.Info.Path, nil, nil, "read-tree", "--reset", "-u", captured.tree); err != nil {
		return err
	}
	indexPath, err := output(ctx, l.Info.Path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	if err = os.WriteFile(indexPath, captured.index, 0600); err != nil {
		return err
	}
	if err := os.MkdirAll(l.Info.Cwd, 0700); err != nil {
		return err
	}
	return nil
}
