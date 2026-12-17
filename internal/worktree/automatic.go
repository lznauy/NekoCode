package worktree

import (
	"bytes"
	"context"
	"strings"
	"time"
)

// HeadIsolationReason permits local changes: an explicit worktree uses HEAD.
func HeadIsolationReason(ctx context.Context, cwd string) string {
	return isolationReason(ctx, cwd, (*gitRepo).headDirectoryReason)
}

// SnapshotIsolationReason permits new files and directories outside HEAD.
func SnapshotIsolationReason(ctx context.Context, cwd string) string {
	return isolationReason(ctx, cwd, (*gitRepo).indexReason)
}

// Automatic selection checks both sources before deciding whether local
// changes require a snapshot. No second index scan is needed for a dirty tree.
func AutomaticIsolationReason(ctx context.Context, cwd string) string {
	return isolationReason(ctx, cwd, (*gitRepo).headDirectoryReason, (*gitRepo).indexReason, (*gitRepo).statusReason)
}

// A new checkout needs a working tree and a commit, even for snapshots.
// Reuse the sanitized Git configuration only within this preflight.
func isolationReason(ctx context.Context, cwd string, checks ...func(*gitRepo, context.Context) string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	repo, err := openGit(ctx, cwd)
	if err != nil {
		return "repository_unavailable"
	}
	if _, _, err := repo.repository(ctx); err != nil {
		return "repository_unavailable"
	}
	if _, err := repo.output(ctx, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return "repository_unavailable"
	}
	for _, check := range checks {
		if reason := check(repo, ctx); reason != "" {
			return reason
		}
	}
	return ""
}

func (repo *gitRepo) headDirectoryReason(ctx context.Context) string {
	prefix, err := repo.output(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return "repository_unavailable"
	}
	if prefix != "" {
		kind, err := repo.output(ctx, "cat-file", "-t", "HEAD:"+strings.TrimSuffix(prefix, "/"))
		if err != nil || kind != "tree" {
			return "working_directory_untracked"
		}
	}
	return ""
}

func (repo *gitRepo) indexReason(ctx context.Context) string {
	entries, err := repo.run(ctx, []string{"ls-files", "--stage", "-v", "-z", "--", ":/"}, nil, nil)
	if err != nil {
		return "repository_unavailable"
	}
	return snapshotIndexReason(entries)
}

func (repo *gitRepo) statusReason(ctx context.Context) string {
	status, err := repo.run(ctx, []string{"status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none"}, nil, nil)
	if err != nil {
		return "repository_unavailable"
	}
	if len(status) != 0 {
		return "uncommitted_changes"
	}
	return ""
}

func snapshotIndexReason(entries []byte) string {
	for _, entry := range bytes.Split(entries, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		if entry[0] == 'S' || entry[0] >= 'a' && entry[0] <= 'z' {
			return "index_flags"
		}
		header, _, _ := bytes.Cut(entry, []byte{'\t'})
		fields := bytes.Fields(header)
		if len(fields) != 4 || string(fields[3]) != "0" {
			return "index_conflict"
		}
		if string(fields[1]) == "160000" {
			return "submodules"
		}
	}
	return ""
}
