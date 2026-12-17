package app

import (
	"context"
	"fmt"
	"strings"

	"nekocode/agent/subagent"
	"nekocode/internal/worktree"
	"nekocode/session"
	"nekocode/tools/capability"
	"nekocode/tools/taskbridge"
)

// Only automatically chosen checkouts need another preflight after queueing.
func planBackgroundCheckout(ctx context.Context, cwd, requested, roleIsolation string, spec *taskbridge.TaskSpec) (taskCheckout, error) {
	plan := taskCheckout{resume: spec.ResumeID != ""}
	switch {
	case requested == "snapshot":
		plan.note, plan.snapshot = "workspace_snapshot", true
		spec.Isolation = "worktree"
	case requested == "shared":
		plan.note = "explicit_shared"
	case spec.Isolation == "" && roleIsolation == "" && !plan.resume && !spec.ReadOnly && !spec.Inspect:
		plan.note, plan.snapshot = automaticWorkspace(ctx, cwd, spec.RequiredTools)
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		if plan.snapshot {
			plan.preflight = worktree.SnapshotIsolationReason
		} else if plan.note == "" {
			plan.preflight = worktree.AutomaticIsolationReason
		}
		if plan.preflight != nil {
			spec.Isolation = "worktree"
		}
	}
	var err error
	spec.Isolation, err = taskIsolation(spec.Isolation, roleIsolation)
	if err != nil || spec.Isolation != "worktree" || plan.resume || plan.preflight != nil {
		return plan, err
	}
	// Explicit and profile-required isolation must never fall back to shared.
	// Opening the checkout still verifies the actual repository after queueing.
	kind, check := "worktree", worktree.HeadIsolationReason
	if plan.snapshot {
		kind, check = "snapshot", worktree.SnapshotIsolationReason
	}
	reason := check(ctx, cwd)
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	if reason == "repository_unavailable" {
		return plan, fmt.Errorf("isolation=%s requires an accessible Git working tree with a committed HEAD. No task was started", kind)
	}
	if reason != "" {
		return plan, fmt.Errorf("isolation=%s unavailable: %s. No task was started", kind, reason)
	}
	return plan, nil
}

func workerSetup(group string, local *subagent.RunConfig, spec taskbridge.TaskSpec, info worktree.Info, taskRefs []string) session.BackgroundSetup {
	setup := session.BackgroundSetup{
		GroupID: group, Isolation: spec.Isolation, WorkspaceKind: "shared",
		ToolCeiling: local.Profile.Tools, Inspect: spec.Inspect, ResultInputs: taskRefs,
	}
	if spec.Isolation == "worktree" {
		setup.WorkspaceKind = "head"
		if info.Snapshot {
			setup.WorkspaceKind = "snapshot"
		}
		setup.WorkspaceBase, setup.SourceHead = info.Base, info.SourceHead
		local.Prompt += fmt.Sprintf("\n[Workspace baseline] workspace_base=%s; source_head=%s. Compare saved Git baselines for incremental review; snapshot file timestamps are not original edit times. Ignored dependencies may be absent.", info.Base, info.SourceHead)
	}
	return setup
}

// Only new, unrestricted workers can automatically select a private checkout.
func automaticWorkspace(ctx context.Context, cwd string, requiredTools []string) (note string, snapshot bool) {
	for _, name := range requiredTools {
		if name == capability.ToolName || strings.HasPrefix(name, "mcp__") {
			return "mcp_requires_shared", false
		}
	}
	reason := worktree.AutomaticIsolationReason(ctx, cwd)
	if reason != "uncommitted_changes" {
		return reason, false
	}
	return "workspace_snapshot", true
}
