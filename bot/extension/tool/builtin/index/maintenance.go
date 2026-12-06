package index

import (
	"context"
	"fmt"

	indexcore "nekocode/bot/extension/tool/builtin/index/core"
	"nekocode/bot/extension/tool/runtime/workspace"
)

// Maintain shares the tool's workspace and lifetime. Exclusive access prevents
// rebuild or close from invalidating an in-flight query.
func (t *IndexTool) Maintain(ctx context.Context, action string) (string, error) {
	if action != "status" && action != "rebuild" {
		return "", fmt.Errorf("usage: /index [status|rebuild]")
	}
	ctx, finish, err := t.operation(ctx, true)
	if err != nil {
		return "", err
	}
	defer finish()
	cwd, err := workspace.WorkingDirectory(ctx)
	if err != nil {
		return "", err
	}
	if t.closed || (t.root != "" && t.root != cwd) {
		return "", fmt.Errorf("index is closed or belongs to another workspace")
	}
	if action == "status" {
		mgr, err := t.ensureInit(ctx)
		if err != nil {
			return "", fmt.Errorf("index unavailable: %w; run /index rebuild", err)
		}
		return mgr.StatusReport()
	}
	if t.mgr != nil {
		previous := t.mgr
		if err := previous.Close(); err != nil {
			t.mgrErr = fmt.Errorf("close index before rebuild: %w", err)
			return "", t.mgrErr
		}
		t.mgr = nil
	}
	t.root = cwd
	manager, backup, err := indexcore.RebuildManagerContext(ctx, cwd)
	t.mgr = manager
	t.mgrErr = err
	if err != nil {
		return "", fmt.Errorf("rebuild failed: %w (backup: %s)", err, backup)
	}
	report, err := t.mgr.StatusReport()
	if err != nil {
		return "", err
	}
	if backup != "" {
		report += "\nPrevious database backup: " + backup
	}
	return "Index rebuilt.\n" + report, nil
}
