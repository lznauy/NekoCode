// Package worktree manages durable Git working copies for delegated tasks.
package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/protocol"
)

// ErrApplyCheck indicates Git rejected the preflight before any target was written.
var ErrApplyCheck = errors.New("patch preflight failed")

var validBase = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

type Info struct {
	Changes        protocol.WorktreeChanges `json:"changes,omitzero"`
	AppliedPatchID string                   `json:"applied_patch_id,omitempty"`
	IndexDigest    string                   `json:"index_digest,omitempty"`
	CheckoutDigest string                   `json:"checkout_digest,omitempty"`
	Snapshot       bool                     `json:"snapshot,omitempty"`
	SourceHead     string                   `json:"source_head,omitempty"`
	TaskID         string                   `json:"task_id"`
	Repository     string                   `json:"repository"`
	CommonDir      string                   `json:"common_dir"`
	Base           string                   `json:"base"`
	Path           string                   `json:"path"`
	Cwd            string                   `json:"cwd"`
	Removing       bool                     `json:"removing,omitempty"`
	Removed        bool                     `json:"removed,omitempty"`
}

// Git starts a snapshot checkout at the source commit and stores its
// synthetic content baseline separately for patch comparisons.
func (i Info) initialHEAD() string {
	if i.Snapshot {
		return i.SourceHead
	}
	return i.Base
}

type Lease struct {
	// CheckWrites is bound by the application before integrating a task.
	CheckWrites    func(context.Context, []string) error
	dir            string
	workspaceState string
	lock           *os.File
	Info           Info
}

// Acquire reserves a task directory for a new checkout.
func Acquire(parent, id string) (*Lease, error) { return acquire(parent, id, true) }

// AcquireExisting takes the same permanent lock for inspection or resume.
// A missing task must not create a checkout directory or a lock.
func AcquireExisting(parent, id string) (*Lease, error) { return acquire(parent, id, false) }

func acquire(parent, id string, create bool) (*Lease, error) {
	checkout, err := fs.WorktreeCheckoutPath(parent, id)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(checkout)
	if create {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "active.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ok, err := filelock.TryLock(f)
	if err != nil || !ok {
		_ = f.Close()
		if err == nil {
			err = fmt.Errorf("worktree task %s is active", id)
		}
		return nil, err
	}
	return &Lease{dir: dir, workspaceState: filepath.Join(fs.NekocodeDataDir("sessions"), parent, "background.json"), lock: f}, nil
}
func (l *Lease) Close() error {
	if l.lock == nil {
		return nil
	}
	f := l.lock
	l.lock = nil
	return f.Close()
}
func canonical(path string) (string, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(p)
}
func output(ctx context.Context, cwd string, args ...string) (string, error) {
	repo, err := openGit(ctx, cwd)
	if err != nil {
		return "", err
	}
	return repo.output(ctx, args...)
}
func repository(ctx context.Context, cwd string) (string, string, error) {
	repo, err := openGit(ctx, cwd)
	if err != nil {
		return "", "", err
	}
	return repo.repository(ctx)
}

func (l *Lease) save() error {
	b, e := json.MarshalIndent(l.Info, "", "  ")
	if e != nil {
		return e
	}
	p := filepath.Join(l.dir, "meta.json")
	tmp := p + ".tmp"
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	return os.Rename(tmp, p)
}

// Open creates from HEAD or validates an existing worktree. Never silently
// replaces a missing worktree during task resume.
func (l *Lease) Open(ctx context.Context, cwd, id string, resume bool) (Info, error) {
	return l.open(ctx, cwd, id, resume, false)
}

// OpenSnapshot creates a private copy of the current staged, unstaged and
// non-ignored untracked files. Parent files and the real index are untouched.
// Its saved base excludes the copied changes from later Diff/Apply operations.
func (l *Lease) OpenSnapshot(ctx context.Context, cwd, id string) (Info, error) {
	return l.open(ctx, cwd, id, false, true)
}

func (l *Lease) open(ctx context.Context, cwd, id string, resume, snapshot bool) (result Info, runErr error) {
	root, common, err := repository(ctx, cwd)
	if err != nil {
		return Info{}, err
	}
	data, err := os.ReadFile(filepath.Join(l.dir, "meta.json"))
	if err == nil {
		if !resume {
			return Info{}, fmt.Errorf("worktree already exists; inspect /worktree list")
		}
		if err = json.Unmarshal(data, &l.Info); err != nil {
			return Info{}, err
		}
		if err = l.validate(ctx, root, common, id); err != nil {
			return Info{}, err
		}
		return l.Info, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Info{}, err
	}
	if resume {
		return Info{}, fmt.Errorf("saved worktree is missing; refusing to recreate it")
	}
	head, err := output(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return Info{}, err
	}
	realcwd, err := canonical(cwd)
	if err != nil {
		return Info{}, err
	}
	rel, err := filepath.Rel(root, realcwd)
	if err != nil {
		return Info{}, err
	}
	path := filepath.Join(l.dir, "tree")
	_, release, err := filelock.UseWorkspaceWriter(ctx, l.workspaceState, []string{path})
	if err != nil {
		return Info{}, err
	}
	defer release()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = fmt.Errorf("unregistered worktree files exist; inspect before explicit discard")
		}
		return Info{}, err
	}
	l.Info = Info{TaskID: id, Repository: root, CommonDir: common, Base: head, Path: path, Cwd: filepath.Join(path, rel)}
	var captured workspaceSnapshot
	if snapshot {
		// Do not publish a manifest or run rollback against a pre-existing
		// snapshot. The zero-OID update below still guards concurrent creation.
		if exists, probeErr := l.snapshotRefExists(ctx); probeErr != nil {
			return Info{}, probeErr
		} else if exists {
			return Info{}, fmt.Errorf("snapshot reference already exists: %s", l.snapshotBaseRef())
		}
		captured, err = l.captureSnapshot(ctx, root, cwd, head)
		if err != nil {
			return Info{}, err
		}
		l.Info.Snapshot, l.Info.SourceHead, l.Info.Base = true, head, captured.base
		l.Info.IndexDigest = captured.indexDigest
	}
	// Persist before creation so a crash still leaves an observable recovery record.
	if err = l.save(); err != nil {
		return Info{}, err
	}
	// This call owns a newly created workspace and no worker has run yet.
	// Recoverable process crashes retain the manifest; ordinary errors clean up.
	defer func() {
		if runErr == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := l.removeLocked(cleanupCtx, true); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("workspace creation cleanup failed; retry /worktree remove %s --discard: %w", id, err))
			return
		}
		if err := os.Remove(filepath.Join(l.dir, "meta.json")); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("remove failed creation manifest: %w", err))
		}
	}()
	if snapshot {
		if _, err = git(ctx, root, nil, nil, "update-ref", "--no-deref", l.snapshotBaseRef(), l.Info.Base, strings.Repeat("0", len(l.Info.Base))); err != nil {
			return Info{}, err
		}
	}
	if _, err = git(ctx, root, nil, nil, "worktree", "add", "--detach", "--no-checkout", "--", path, head); err != nil {
		return Info{}, err
	}
	// Conditional includes can activate only inside the new worktree. Discover
	// and disable its filters before the first checkout of repository files.
	if snapshot {
		if err = l.restoreSnapshot(ctx, captured); err != nil {
			return Info{}, err
		}
	} else {
		if _, err = git(ctx, path, nil, nil, "reset", "--hard", head); err != nil {
			return Info{}, err
		}
	}
	if err = l.validate(ctx, root, common, id); err != nil {
		return Info{}, err
	}
	// Record what Git actually checked out, before releasing the workspace
	// reservation. Attribute and autocrlf settings may change before pruning.
	l.Info.CheckoutDigest, err = checkoutDigest(ctx, path)
	if err != nil {
		return Info{}, err
	}
	if err = l.save(); err != nil {
		return Info{}, err
	}
	return l.Info, nil
}
func (l *Lease) validate(ctx context.Context, root, common, id string) error {
	if err := l.validateCheckout(ctx, root, common, id); err != nil {
		return err
	}
	realcwd, err := canonical(l.Info.Cwd)
	if err != nil || realcwd != l.Info.Cwd {
		return fmt.Errorf("worktree cwd missing or replaced")
	}
	if info, err := os.Lstat(realcwd); err != nil || !info.IsDir() {
		return fmt.Errorf("worktree cwd is not a directory")
	}
	return nil
}

// Review and cleanup operate on the registered root. The original working
// subdirectory can disappear when a task renames a package.
func (l *Lease) validateCheckout(ctx context.Context, root, common, id string) error {
	i := l.Info
	if i.Removed || i.Removing {
		return fmt.Errorf("worktree was removed; start a new task")
	}
	if !validBase.MatchString(i.Base) {
		return fmt.Errorf("invalid worktree base commit")
	}
	if i.Snapshot && !validBase.MatchString(i.SourceHead) {
		return fmt.Errorf("invalid snapshot source commit")
	}
	if i.TaskID != id || i.Repository != root || i.CommonDir != common || i.Path != filepath.Join(l.dir, "tree") {
		return fmt.Errorf("worktree identity mismatch")
	}
	path, err := canonical(i.Path)
	if err != nil || path != i.Path {
		return fmt.Errorf("worktree path missing or replaced")
	}
	rel, err := filepath.Rel(i.Path, i.Cwd)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid worktree cwd")
	}
	actual, actualCommon, err := repository(ctx, i.Path)
	if err != nil {
		return err
	}
	if actual != i.Path || actualCommon != common {
		return fmt.Errorf("worktree repository mismatch")
	}
	if i.Snapshot {
		base, err := output(ctx, i.Path, "rev-parse", "--verify", l.snapshotBaseRef()+"^{commit}")
		if err != nil || base != i.Base {
			return fmt.Errorf("snapshot base is missing or changed; result retained")
		}
	}
	return nil
}

func (l *Lease) Load(ctx context.Context, cwd, id string) (Info, error) {
	return l.Open(ctx, cwd, id, true)
}

// LoadForReview checks the repository and snapshot without resuming a worker
// in a directory that the task may have moved or deleted.
func (l *Lease) LoadForReview(ctx context.Context, cwd, id string) (Info, error) {
	info, err := l.loadMetadata(ctx, cwd, id, false)
	if err != nil {
		return Info{}, err
	}
	if err := l.validateCheckout(ctx, info.Repository, info.CommonDir, id); err != nil {
		return Info{}, err
	}
	return info, nil
}

// PatchID binds a review to the exact binary patch, including new files.
func PatchID(patch []byte) string { return fmt.Sprintf("%x", sha256.Sum256(patch)) }

// ApplyCheckpoint is called while the repository apply lock is held. Begin
// runs only after a non-empty patch passes the apply preflight. Every Capture
// is completed before any working-copy write, and each successful Capture has
// a matching Finalize even when the real apply fails.
type ApplyCheckpoint interface {
	Begin() error
	Capture(path string) error
	Finalize(path string) error
}

// Diff uses a temporary index: new files are included without changing the
// task's staging state. The saved base includes any commits made in the task.
func (l *Lease) Diff(ctx context.Context) ([]byte, error) {
	patch, _, err := l.diff(ctx, diffOptions{patch: true})
	return patch, err
}

// PreflightDiff checks every member of a batch before the first write.
// ApplyReviewed rechecks the exact targets under the workspace reservation.
func (l *Lease) PreflightDiff(ctx context.Context) ([]byte, error) {
	if l.CheckWrites == nil {
		return nil, errors.New("worktree write policy unavailable")
	}
	patch, raw, err := l.diff(ctx, diffOptions{patch: true, raw: true})
	if err != nil || len(patch) == 0 {
		return patch, err
	}
	files, err := parseChanges(raw, true)
	if err != nil {
		return nil, err
	}
	files.markPathCollisions(l.Info.Repository)
	return patch, l.CheckWrites(ctx, files.paths(l.Info.Repository))
}

type diffOptions struct {
	patch, raw bool
	stats      *protocol.WorktreeChanges
	forRemoval bool
}

// Generate only the requested outputs from the same frozen index. Raw paths
// remain independent of patch text, including for binary files and newlines.
func (l *Lease) diff(ctx context.Context, opts diffOptions) (patch, raw []byte, err error) {
	if !validBase.MatchString(l.Info.Base) {
		return nil, nil, fmt.Errorf("invalid worktree base commit")
	}
	f, err := os.CreateTemp(l.dir, "diff-index-")
	if err != nil {
		return nil, nil, err
	}
	p := f.Name()
	if err := errors.Join(f.Close(), os.Remove(p)); err != nil {
		return nil, nil, fmt.Errorf("prepare temporary index: %w", err)
	}
	defer cleanup.Remove(p)
	// Preserve the actual tracked set, including force-added ignored files and
	// entries staged since HEAD. Reconstruct instead of modifying the real index.
	entries, err := git(ctx, l.Info.Path, nil, nil, "ls-files", "--stage", "--full-name", "-z")
	if err != nil {
		return nil, nil, err
	}
	if opts.forRemoval {
		if err := checkRemovableSubmodules(l.Info.Path, entries); err != nil {
			return nil, nil, err
		}
	}
	env := []string{"GIT_INDEX_FILE=" + p}
	// Preserve every baseline path, including untracked snapshot files that
	// a later ignore rule would otherwise turn into spurious deletions.
	if _, err = git(ctx, l.Info.Path, nil, env, "read-tree", l.Info.Base); err != nil {
		return nil, nil, err
	}
	if _, err = git(ctx, l.Info.Path, entries, env, "update-index", "--replace", "-z", "--index-info"); err != nil {
		return nil, nil, err
	}
	if err = freezeWorkingTreeIndex(ctx, l.Info.Path, env, opts.forRemoval); err != nil {
		return nil, nil, err
	}
	base := []string{"diff", "--cached", "--no-color", "--no-relative", "--no-ext-diff", "--no-textconv"}
	run := func(flags ...string) ([]byte, error) {
		args := append(base, flags...)
		return git(ctx, l.Info.Path, nil, env, append(args, l.Info.Base, "--")...)
	}
	if opts.patch {
		// Keep patches applicable even when the user prefers zero-context diffs.
		patch, err = run("--binary", "--find-renames", "--unified=3", "--src-prefix=a/", "--dst-prefix=b/")
		if err != nil || len(patch) == 0 {
			return patch, nil, err
		}
	}
	if opts.raw {
		raw, err = run("--raw", "--no-abbrev", "-z", "--find-renames")
		if err != nil {
			return nil, nil, err
		}
	}
	if opts.stats != nil {
		data, e := run("--numstat", "-z", "--no-renames")
		if e != nil {
			return nil, nil, e
		}
		*opts.stats, err = numstat(data)
	}
	return patch, raw, err
}

// Git reads every tracked and untracked file for this refresh. Exclude tool
// writes only until the private index is frozen. Git reads immutable objects
// afterwards. The removal command already reserves its checkout.
func freezeWorkingTreeIndex(ctx context.Context, checkout string, env []string, reserved bool) error {
	if !reserved {
		release, err := filelock.LockToolPath(ctx, checkout, true)
		if err != nil {
			return err
		}
		defer release()
	}
	_, err := git(ctx, checkout, nil, env, "add", "--all", "--", ".")
	return err
}

// Parent status cannot see ignored files or detached history inside a populated
// submodule. Keep its checkout accessible for review until explicit discard.
func checkRemovableSubmodules(root string, entries []byte) error {
	for entry := range bytes.SplitSeq(entries, []byte{0}) {
		if !bytes.HasPrefix(entry, []byte("160000 ")) {
			continue
		}
		_, path, _ := bytes.Cut(entry, []byte{'\t'})
		contents, err := os.ReadDir(filepath.Join(root, string(path)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if len(contents) != 0 {
			return fmt.Errorf("worktree contains a populated submodule; review before remove <id> --discard")
		}
	}
	return nil
}

func (l *Lease) Apply(ctx context.Context, cp ApplyCheckpoint) (changed bool, err error) {
	return l.apply(ctx, cp, "", false)
}

// ApplyReviewed checks the patch from the same frozen index used for application.
func (l *Lease) ApplyReviewed(ctx context.Context, cp ApplyCheckpoint, reviewed string) (bool, error) {
	if reviewed == "" {
		return false, errors.New("missing reviewed patch_id")
	}
	return l.apply(ctx, cp, reviewed, false)
}

// ApplyReviewedFiles lets the coordinator integrate independent files even if
// other files conflict. A partial result reports both changed and ErrApplyCheck.
func (l *Lease) ApplyReviewedFiles(ctx context.Context, cp ApplyCheckpoint, reviewed string) (bool, error) {
	if reviewed == "" {
		return false, errors.New("missing reviewed patch_id")
	}
	return l.apply(ctx, cp, reviewed, true)
}

func (l *Lease) apply(ctx context.Context, cp ApplyCheckpoint, reviewed string, partial bool) (changed bool, err error) {
	// Git apply does not lock working-copy files. Serialize our integrations
	// across tasks, sessions and processes before checking or rewriting them.
	lock, err := os.OpenFile(filepath.Join(l.Info.CommonDir, "nekocode-worktree-apply.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false, err
	}
	defer cleanup.Close(lock)
	for {
		ok, err := filelock.TryLock(lock)
		if err != nil {
			return false, err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}

	var stats protocol.WorktreeChanges
	patch, raw, err := l.diff(ctx, diffOptions{patch: true, raw: true, stats: &stats})
	if err != nil {
		return false, err
	}
	id := PatchID(patch)
	if reviewed != "" && id != reviewed {
		return false, fmt.Errorf("patch changed or selection mismatch. No files applied. A batch patch_id cannot apply one task. Run worktree_diff(task_id=%q) again without a cursor, review it, then use its new patch_id for that task", l.Info.TaskID)
	}
	if len(patch) == 0 {
		return false, nil
	}
	files, err := parseChanges(raw, cp != nil || l.CheckWrites != nil)
	if err != nil {
		return false, err
	}
	files.markPathCollisions(l.Info.Repository)
	paths := files.paths(l.Info.Repository)
	targets := paths
	if cp == nil {
		// Without a checkpoint Git can also replace a symlink directory entry.
		targets = make([]string, 0, len(paths))
		for _, path := range paths {
			targets = append(targets, filepath.Dir(path))
		}
	}
	ctx, release, err := filelock.UseWorkspaceWriter(ctx, l.workspaceState, targets)
	if err != nil {
		return false, err
	}
	defer release()
	if l.CheckWrites != nil {
		if err := l.CheckWrites(ctx, paths); err != nil {
			return false, err
		}
	}
	patch, ready, skipped, err := l.prepareIntegration(ctx, files, patch, partial, false)
	if err != nil {
		return false, err
	}
	changed, err = l.writePatch(ctx, cp, ready, patch)
	if !changed {
		return false, err
	}
	stats.State = "applied"
	if len(skipped) > 0 {
		stats.State = "changed"
		id = PatchID(patch) // Never mark the complete reviewed patch as applied.
	}
	l.Info.Changes = stats
	l.Info.AppliedPatchID = id
	if saveErr := l.save(); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("persist application record: %w", saveErr))
	}
	if len(skipped) > 0 && err == nil {
		err = conflictError(skipped)
	}
	return true, err
}

func (l *Lease) writePatch(ctx context.Context, cp ApplyCheckpoint, files fileChanges, patch []byte) (changed bool, err error) {
	paths := files.paths(l.Info.Repository)
	if cp != nil {
		if err = cp.Begin(); err != nil {
			return false, err
		}
		captured := 0
		defer func() {
			for _, path := range paths[:captured] {
				err = errors.Join(err, cp.Finalize(path))
			}
		}()
		for _, path := range paths {
			if err = cp.Capture(path); err != nil {
				return false, err
			}
			captured++
		}
	}
	// Checkpoint capture can take time. External editors do not hold our locks.
	for _, change := range files {
		same, e := change.matchesParent(ctx, l.Info.Repository)
		if e != nil && !errors.Is(e, ErrApplyCheck) {
			return false, e
		}
		if !same {
			return false, fmt.Errorf("parent changed during integration of %q, review again", change.before.name)
		}
	}
	if _, err = git(ctx, l.Info.Repository, patch, nil, "apply", "--whitespace=nowarn", "--binary", "-"); err != nil {
		return false, err
	}
	return true, nil
}

// LoadForRemoval tolerates incomplete creation, but never trusts saved paths
// outside this task directory. Remove still checks existing files unless discard is explicit.
func (l *Lease) LoadForRemoval(ctx context.Context, cwd, id string) (Info, error) {
	return l.loadMetadata(ctx, cwd, id, false)
}

func (l *Lease) loadMetadata(ctx context.Context, cwd, id string, includeRemoved bool) (Info, error) {
	root, common, err := repository(ctx, cwd)
	if err != nil {
		return Info{}, err
	}
	b, err := os.ReadFile(filepath.Join(l.dir, "meta.json"))
	if err != nil {
		return Info{}, err
	}
	if err = json.Unmarshal(b, &l.Info); err != nil {
		return Info{}, err
	}
	i := l.Info
	if !validBase.MatchString(i.Base) || i.Snapshot && !validBase.MatchString(i.SourceHead) {
		return Info{}, fmt.Errorf("invalid worktree base commit")
	}
	if i.TaskID != id || i.Repository != root || i.CommonDir != common || i.Path != filepath.Join(l.dir, "tree") {
		return Info{}, fmt.Errorf("worktree identity mismatch")
	}
	if i.Removed && !includeRemoved {
		return Info{}, fmt.Errorf("worktree already removed")
	}
	actualDir, err := canonical(l.dir)
	if err != nil || actualDir != l.dir {
		return Info{}, fmt.Errorf("worktree management directory replaced")
	}
	if stat, err := os.Lstat(i.Path); err == nil && stat.Mode()&os.ModeSymlink != 0 {
		return Info{}, fmt.Errorf("worktree path replaced by symlink")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Info{}, err
	}
	return i, nil
}

func (l *Lease) Remove(ctx context.Context, discard bool) error {
	ctx, release, err := filelock.UseWorkspaceWriter(ctx, l.workspaceState, []string{l.Info.Path})
	if err != nil {
		return err
	}
	defer release()
	return l.removeLocked(ctx, discard)
}

// The caller owns the checkout's workspace reservation through cleanup.
func (l *Lease) removeLocked(ctx context.Context, discard bool) error {
	return l.removeCheckout(ctx, removal{discard: discard})
}

type removal struct{ discard, prune, preview, orphan bool }

func (l *Lease) removeCheckout(ctx context.Context, opt removal) error {
	discard := opt.discard
	_, pathErr := os.Lstat(l.Info.Path)
	if pathErr != nil && !errors.Is(pathErr, os.ErrNotExist) {
		return pathErr
	}
	if opt.prune && !discard {
		if err := l.checkBaseline(ctx); err != nil {
			return err
		}
	} else if !discard && (!l.Info.Removing || !errors.Is(pathErr, os.ErrNotExist)) {
		status, err := git(ctx, l.Info.Path, nil, nil, "status", "--porcelain=v1", "--ignored=matching", "--untracked-files=all", "--ignore-submodules=none", "-z")
		if err != nil {
			return err
		}
		if len(status) > 0 {
			return fmt.Errorf("worktree contains modified, untracked or ignored files; review before remove <id> --discard")
		}
		patch, _, err := l.diff(ctx, diffOptions{patch: true, forRemoval: true})
		if err != nil {
			return err
		}
		if len(patch) > 0 {
			return fmt.Errorf("worktree contains changes; use remove <id> --discard only after reviewing or applying them")
		}
		// After an index refresh, status and diff can both hide EOL-only edits.
		if err := l.checkCheckoutBytes(ctx); err != nil {
			return err
		}
	}
	listed, err := git(ctx, l.Info.Repository, nil, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	// Git keeps HEAD in the registration even if an interrupted operation
	// left no checkout on disk. Recheck it on every non-discard retry.
	var head, mainHead string
	var registered, detached, locked bool
	// The first record is the main worktree, which Git cannot remove.
	// Other linked worktrees can be removed or pruned independently.
	for i, entry := range bytes.Split(listed, []byte{0, 0}) {
		path, fields, _ := bytes.Cut(entry, []byte{0})
		if i != 0 && string(path) != "worktree "+l.Info.Path {
			continue
		}
		var oid string
		for field := range bytes.SplitSeq(fields, []byte{0}) {
			if string(field) == "detached" {
				detached = true
			}
			if bytes.HasPrefix(field, []byte("locked")) {
				locked = true
			}
			if value, ok := bytes.CutPrefix(field, []byte("HEAD ")); ok {
				oid = string(value)
			}
		}
		if i == 0 {
			detached, locked = false, false
			mainHead = oid
			continue
		}
		registered, head = true, oid
		break
	}
	if opt.prune && (!registered || locked || !detached || (!discard && head != l.Info.initialHEAD())) {
		return fmt.Errorf("registration, lock or HEAD needs review")
	}
	if !discard && registered && (head == "" || head != mainHead) {
		if !validBase.MatchString(head) {
			return fmt.Errorf("cannot verify worktree HEAD; inspect before removal")
		}
		// Saved branches or tags protect HEAD even when the final patch is
		// empty. The synthetic snapshot ref is deleted by this operation.
		ref, err := output(ctx, l.Info.Repository, "for-each-ref", "--count=1", "--format=%(refname)", "--contains="+head, "refs/heads", "refs/tags", "refs/remotes")
		if err != nil {
			return err
		}
		if ref == "" {
			return fmt.Errorf("worktree contains commits without a branch or tag; save its HEAD or explicitly remove <id> --discard")
		}
	}
	if !registered && !discard && (!l.Info.Removing || pathErr == nil) {
		return fmt.Errorf("worktree registration missing; review before explicit discard")
	}
	if opt.preview {
		return nil
	}
	if !l.Info.Removing {
		l.Info.Removing = true
		if err := l.save(); err != nil {
			l.Info.Removing = false
			return err
		}
	}
	if registered {
		args := []string{"worktree", "remove"}
		// Snapshot files can differ from HEAD even at their exact initial
		// baseline. Pruning verified every file and the index under the writer lock.
		if discard || opt.prune && l.Info.Snapshot {
			args = append(args, "--force")
		}
		if _, err := git(ctx, l.Info.Repository, nil, nil, append(args, "--", l.Info.Path)...); err != nil {
			return err
		}
	}
	// Interrupted creation may leave files without a registered worktree.
	dir, err := os.OpenRoot(l.dir)
	if err != nil {
		return err
	}
	defer cleanup.Close(dir)
	if err = dir.RemoveAll("tree"); err != nil {
		return err
	}
	if l.Info.Snapshot {
		if err = l.removeSnapshotRef(ctx); err != nil {
			return err
		}
	}
	l.Info.Removed = true
	l.Info.Removing = false
	if err := l.save(); err != nil {
		l.Info.Removed = false
		l.Info.Removing = true
		return err
	}
	return nil
}

func List(parent string) ([]Info, error) {
	return list(parent, false)
}

func list(parent string, includeRemoved bool) ([]Info, error) {
	if !fs.ValidWorktreeID(parent) {
		return nil, fmt.Errorf("invalid session ID")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".nekocode", "worktrees", parent)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []Info
	for _, entry := range entries {
		if !entry.IsDir() || !fs.ValidWorktreeID(entry.Name()) {
			continue
		}
		b, e := os.ReadFile(filepath.Join(dir, entry.Name(), "meta.json"))
		var i Info
		if e == nil && json.Unmarshal(b, &i) == nil && (includeRemoved || !i.Removed) && i.TaskID == entry.Name() {
			if i.Changes.State == "pending" {
				// Older handoffs used a delivery term for an observed file delta.
				i.Changes.State = "changed"
			}
			result = append(result, i)
		}
	}
	return result, nil
}
