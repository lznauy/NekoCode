package worktree

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"time"

	"nekocode/protocol"
)

const workspaceStatusTimeout = 750 * time.Millisecond

// Changes returns aggregate tracked line changes relative to HEAD
// and the number of untracked files. It never includes paths or file content.
func Changes(cwd string) protocol.WorkspaceChanges {
	ctx, cancel := context.WithTimeout(context.Background(), workspaceStatusTimeout)
	defer cancel()

	repo, err := openGit(ctx, cwd)
	if err != nil {
		return protocol.WorkspaceChanges{}
	}
	output := func(args ...string) ([]byte, error) {
		return repo.run(ctx, args, nil, nil)
	}
	untracked, err := output("ls-files", "--others", "--exclude-standard", "-z", "--", ":/")
	if err != nil {
		return protocol.WorkspaceChanges{}
	}
	diffArgs := []string{"diff", "--numstat", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-relative", "-z"}
	stats, err := output(append(diffArgs, "HEAD", "--", ":/")...)
	if err != nil {
		// Before the first commit, compare the tracked working copy directly
		// to the empty tree in the repository's object format.
		_, headErr := repo.output(ctx, "rev-parse", "--verify", "-q", "HEAD")
		var exit *exec.ExitError
		if !errors.As(headErr, &exit) || exit.ExitCode() != 1 {
			return protocol.WorkspaceChanges{}
		}
		empty, err := repo.output(ctx, "hash-object", "-t", "tree", "--stdin")
		if err != nil {
			return protocol.WorkspaceChanges{}
		}
		stats, err = output(append(diffArgs, empty, "--", ":/")...)
		if err != nil {
			return protocol.WorkspaceChanges{}
		}
	}
	added, deleted := parseNumstat(stats)
	return protocol.WorkspaceChanges{
		Added: added, Deleted: deleted,
		Untracked: bytes.Count(untracked, []byte{0}), Available: true,
	}
}

func parseNumstat(data []byte) (added, deleted int) {
	for record := range bytes.SplitSeq(data, []byte{0}) {
		adds, rest, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			continue
		}
		dels, _, ok := bytes.Cut(rest, []byte{'\t'})
		if ok {
			added += parseStat(adds)
			deleted += parseStat(dels)
		}
	}
	return added, deleted
}

func parseStat(value []byte) int {
	n, _ := strconv.Atoi(string(value)) // Binary files use "-" and contribute zero lines.
	return max(n, 0)
}
