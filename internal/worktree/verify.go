package worktree

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"nekocode/internal/filelock"
	"nekocode/protocol"
)

// PatchStatus describes applicability to the current working copy, never
// provenance, exact file equality, or functional verification.
type PatchStatus = protocol.WorktreeVerification

// Verify uses the retained task's current patch, including resumed edits.
// The real index and both working copies stay untouched.
func (l *Lease) Verify(ctx context.Context) (PatchStatus, error) {
	patch, raw, err := l.diff(ctx, diffOptions{patch: true, raw: true})
	if err != nil {
		return PatchStatus{}, err
	}
	return l.verifyPatch(ctx, patch, raw)
}

func (l *Lease) verifyPatch(ctx context.Context, patch, raw []byte) (PatchStatus, error) {
	if len(patch) == 0 {
		return PatchStatus{Empty: true}, nil
	}
	files, err := parseChanges(raw, false)
	if err != nil {
		return PatchStatus{}, err
	}
	release, err := filelock.LockToolPath(ctx, l.Info.Repository, true)
	if err != nil {
		return PatchStatus{}, err
	}
	defer release()
	files.markPathCollisions(l.Info.Repository)
	check := func(reverse bool) (bool, error) {
		_, _, _, err := l.prepareIntegration(ctx, files, patch, false, reverse)
		if errors.Is(err, ErrApplyCheck) {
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

// Only a negative applicability check may be skipped during batch integration.
// Repository setup failures, cancellation and fatal Git errors must stop it.
func (l *Lease) checkPatch(ctx context.Context, patch []byte, reverse bool) error {
	repo, err := openGit(ctx, l.Info.Repository)
	if err != nil {
		return err
	}
	args := []string{"apply", "--check", "--binary", "--whitespace=nowarn"}
	if reverse {
		args = append(args, "--reverse")
	}
	_, err = repo.run(ctx, append(args, "-"), patch, nil)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return fmt.Errorf("%w: %w", ErrApplyCheck, err)
	}
	return err
}
