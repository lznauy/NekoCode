package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/google/uuid"

	"nekocode/extension/roles"
	"nekocode/internal/app/delegation"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

// Only a resume carries a previous execution binding and update sequence.
// A fork inherits the source's limits and a pinned report, with a new identity.
type backgroundOrigin struct {
	id, group, handoff    string
	ceiling, renderedRefs []string
	saved                 session.SubagentInfo
}

func resolveBackgroundOrigin(ctx context.Context, parentID string, spec *taskbridge.TaskSpec) (backgroundOrigin, error) {
	if spec.ResumeID != "" {
		saved, err := resumeBackgroundSpec(ctx, parentID, spec)
		if err != nil {
			return backgroundOrigin{}, err
		}
		return backgroundOrigin{id: spec.ResumeID, group: saved.GroupID, ceiling: saved.ToolCeiling, saved: saved}, nil
	}
	origin := backgroundOrigin{id: uuid.NewString()}
	if spec.ForkID == "" {
		return origin, nil
	}
	metadata, page, handoff, err := delegation.CaptureHandoff(ctx, parentID, spec.ForkID)
	if err != nil {
		return backgroundOrigin{}, err
	}
	spec.Inspect = spec.Inspect || metadata.Inspect
	origin.group, origin.ceiling = metadata.GroupID, metadata.ToolCeiling
	if origin.ceiling == nil {
		return backgroundOrigin{}, fmt.Errorf("source executor has no saved tool ceiling")
	}
	// This reader exposes only explicitly pinned report inputs, not execution tools.
	origin.ceiling = append(slices.Clone(origin.ceiling), "task_result")
	if spec.Skills == nil {
		spec.Skills = slices.Clone(metadata.Skills)
	}
	if !slices.Contains(spec.InputRefs, page.Ref) {
		spec.InputRefs = append(slices.Clone(spec.InputRefs), page.Ref)
	}
	if len(spec.InputRefs) > protocol.MaxBackgroundInputs {
		return backgroundOrigin{}, fmt.Errorf("fork source plus inputs exceed %d result references", protocol.MaxBackgroundInputs)
	}

	origin.handoff = handoff
	origin.renderedRefs = []string{page.Ref}
	return origin, nil
}

// A resume inherits the original identity, workspace and input ceiling.
func resumeBackgroundSpec(ctx context.Context, parentID string, spec *taskbridge.TaskSpec) (session.SubagentInfo, error) {
	metadata, err := session.ReadSubagentMetadata(parentID, spec.ResumeID)
	if errors.Is(err, os.ErrNotExist) {
		return session.SubagentInfo{}, &taskbridge.InvalidSubmission{Err: fmt.Errorf("resume_id not found in this session. Use task_list items[].id, never attempt_id. For new work omit resume_id and provide a prompt. No task was started")}
	}
	if err != nil {
		return session.SubagentInfo{}, err
	}
	if !metadata.AllowsBackgroundResume(protocol.TaskRoleFromContext(ctx)) {
		return session.SubagentInfo{}, fmt.Errorf("task unavailable in the current role")
	}
	if metadata.Profile == "" && metadata.LatestAttempt == nil {
		return session.SubagentInfo{}, fmt.Errorf("task setup stopped before its first execution attempt; inspect the original setup failure and submit a new task with the corrected workspace settings")
	}
	if metadata.Profile != roles.ExecutorID {
		return session.SubagentInfo{}, fmt.Errorf("cannot resume legacy %s task in Super Agent; submit a new executor task", metadata.Profile)
	}
	if spec.InputRefs == nil {
		spec.InputRefs = slices.Clone(metadata.ResultInputs)
	} else {
		for _, ref := range spec.InputRefs {
			if !slices.Contains(metadata.ResultInputs, ref) {
				return session.SubagentInfo{}, fmt.Errorf("cannot expand result inputs on resume; create a new executor task")
			}
		}
	}
	if spec.Title == "" {
		spec.Title = metadata.Title
	}
	spec.Inspect = spec.Inspect || metadata.Inspect
	if spec.Isolation == "" {
		spec.Isolation = metadata.Isolation
	}
	if spec.Isolation != metadata.Isolation {
		return session.SubagentInfo{}, fmt.Errorf("cannot change isolation on resume")
	}
	if spec.Skills == nil {
		spec.Skills = metadata.Skills
	}
	return metadata, nil
}
