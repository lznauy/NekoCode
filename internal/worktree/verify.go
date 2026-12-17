package worktree

import (
	"context"
	"errors"
	"os/exec"

	"nekocode/internal/filelock"
)

// PatchStatus describes applicability to the current working copy, never
// provenance, exact file equality, or functional verification.
type PatchStatus struct {
	Empty, Forward, Reverse bool
}

// Verify uses the retained task's current patch, including resumed edits.
// The real index and both working copies stay untouched.
func (l *Lease) Verify(ctx context.Context) (PatchStatus, error) {
	patch, err := l.Diff(ctx)
	if err != nil {
		return PatchStatus{}, err
	}
	if len(patch) == 0 {
		return PatchStatus{Empty: true}, nil
	}
	release, err := filelock.LockToolPath(ctx, l.Info.Repository, true)
	if err != nil {
		return PatchStatus{}, err
	}
	defer release()
	check := func(reverse bool) (bool, error) {
		args := []string{"apply", "--check", "--binary", "--whitespace=nowarn"}
		if reverse {
			args = append(args, "--reverse")
		}
		_, err := git(ctx, l.Info.Repository, patch, nil, append(args, "-")...)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return err == nil, err
	}
	var s PatchStatus
	s.Forward, err = check(false)
	if err == nil {
		s.Reverse, err = check(true)
	}
	return s, err
}
