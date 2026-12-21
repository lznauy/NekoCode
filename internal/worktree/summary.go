package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"

	"nekocode/protocol"
)

// Summarize uses the same frozen working files as Diff, including untracked
// files and excluding the changes inherited from a private snapshot.
func (l *Lease) Summarize(ctx context.Context) (protocol.WorktreeChanges, error) {
	var stats protocol.WorktreeChanges
	review := l.Info.AppliedPatchID != ""
	patch, raw, err := l.diff(ctx, diffOptions{patch: review, raw: review, stats: &stats})
	if err != nil {
		l.Info.Changes = protocol.WorktreeChanges{State: "unknown"}
		return l.Info.Changes, errors.Join(err, l.save())
	}
	stats.State = "changed"
	if stats.Files == 0 {
		stats.State = "none"
	} else if len(patch) > 0 && l.Info.AppliedPatchID == PatchID(patch) {
		// An unchanged task can be resumed after a parent rewind. The
		// recorded digest proves a previous application, not its current effect.
		var status PatchStatus
		status, err = l.verifyPatch(ctx, patch, raw)
		switch {
		case err != nil || status.Forward == status.Reverse:
			stats.State = "unknown"
		case status.Reverse:
			stats.State = "applied"
		}
	}
	l.Info.Changes = stats
	return stats, errors.Join(err, l.save())
}

func numstat(data []byte) (protocol.WorktreeChanges, error) {
	var stats protocol.WorktreeChanges
	for record := range bytes.SplitSeq(data, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		added, rest, ok := bytes.Cut(record, []byte{'\t'})
		deleted, _, ok2 := bytes.Cut(rest, []byte{'\t'})
		if !ok || !ok2 {
			return stats, fmt.Errorf("invalid git numstat record")
		}
		stats.Files++
		if string(added) == "-" && string(deleted) == "-" {
			stats.Binary++
			continue
		}
		a, err := strconv.Atoi(string(added))
		if err != nil {
			return stats, err
		}
		d, err := strconv.Atoi(string(deleted))
		if err != nil {
			return stats, err
		}
		stats.Added += a
		stats.Deleted += d
	}
	return stats, nil
}
