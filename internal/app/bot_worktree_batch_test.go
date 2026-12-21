package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/app/delegation"
	"nekocode/internal/testutil"
	"nekocode/internal/worktree"
	"nekocode/session"
	"nekocode/tools/catalog"
	"nekocode/tools/taskbridge"
)

func batchGit(t *testing.T, args ...string) string {
	t.Helper()
	data, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, data, err)
	}
	return string(data)
}

func checkBatchFile(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s: %q %v, want %q", path, got, err, want)
	}
}

// Two workers compete for the same line. A third edits a different line
// inside the same diff context. Reuse the retained checkouts after each rewind.
func TestWorktreeBatchOrdersAndRewind(t *testing.T) {
	b := newWorktreeTestBot(t)
	sid := b.EnsureSessionIdentity()
	ctx := t.Context()
	const shared = "service.ini"
	const base = "limit=5\n# local note\nretries=1\n"
	writeWorkspaceFile(t, shared, "limit=4\n# committed\nretries=1\n")
	batchGit(t, "add", shared)
	batchGit(t, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "service")
	writeWorkspaceFile(t, shared, "limit=5\n# committed\nretries=1\n")
	batchGit(t, "add", shared)
	writeWorkspaceFile(t, shared, base)
	writeWorkspaceFile(t, "private", "local only\n")
	index := batchGit(t, "ls-files", "--stage")
	changes := map[string]string{
		"primary": strings.Replace(base, "limit=5", "limit=8", 1),
		"backup":  strings.Replace(base, "limit=5", "limit=9", 1),
		"retry":   strings.Replace(base, "retries=1", "retries=3", 1),
	}
	for id, data := range changes {
		lease, err := worktree.Acquire(sid, id)
		testutil.Check(t, err)
		info, err := lease.OpenSnapshot(ctx, b.cwd, id)
		testutil.Cleanup(t, lease.Close)
		testutil.Check(t, err)
		writeWorkspaceFile(t, filepath.Join(info.Path, shared), data)
		writeWorkspaceFile(t, filepath.Join(info.Path, id+".txt"), id+"\n")
	}
	diff := worktreeTool{bot: b, name: "worktree_diff"}
	apply := worktreeTool{bot: b, name: "worktree_apply"}
	cp := b.sessions.checkpoints
	for _, order := range [][]string{
		{"primary", "backup", "retry"}, {"primary", "retry", "backup"}, {"retry", "primary", "backup"},
		{"backup", "primary", "retry"}, {"backup", "retry", "primary"}, {"retry", "backup", "primary"},
	} {
		if !t.Run(strings.Join(order, "-"), func(t *testing.T) {
			ctx := t.Context()
			args := map[string]any{"task_ids": order}
			review, err := diff.Execute(ctx, args)
			testutil.Check(t, err)
			header, _, _ := strings.Cut(review.Text, "\n")
			args["patch_id"] = strings.TrimPrefix(header, "patch_id=")
			turn, err := cp.BeginMessage(sid, "integrate")
			testutil.Check(t, err)
			out, err := apply.Execute(ctx, args)
			testutil.Check(t, cp.Finish(sid))
			if !errors.Is(err, worktree.ErrApplyCheck) || !out.WorkspaceChanged {
				t.Fatalf("batch: %+v %v", out, err)
			}
			lines := strings.Split(err.Error(), "\n")
			winner := ""
			for i, id := range order {
				want := id + " applied"
				if id != "retry" {
					if winner == "" {
						winner = id
					} else {
						want = id + ` partially applied: patch preflight failed: conflicting paths ["service.ini"]`
					}
				}
				if len(lines) <= i || lines[i] != want {
					t.Fatalf("wanted %q at %d, got %v", want, i, lines)
				}
				checkBatchFile(t, id+".txt", id+"\n")
			}
			checkBatchFile(t, shared, strings.Replace(changes[winner], "retries=1", "retries=3", 1))
			if got := batchGit(t, "ls-files", "--stage"); got != index {
				t.Fatal("application changed staging")
			}
			// All original patches are still available for a fresh review.
			reviewed, err := diff.Execute(ctx, map[string]any{"task_ids": order})
			if err != nil || reviewed.Text != review.Text {
				t.Fatalf("worker checkout changed: %v", err)
			}
			result, err := cp.Rewind(sid, turn)
			testutil.Check(t, err)
			testutil.Check(t, cp.AcknowledgeRecovered(sid, result.RewindID))
			checkBatchFile(t, shared, base)
			checkBatchFile(t, "private", "local only\n")
			if batchGit(t, "ls-files", "--stage") != index {
				t.Fatal("rewind changed staging")
			}
			for _, id := range order {
				if _, err := os.Lstat(id + ".txt"); !os.IsNotExist(err) {
					t.Fatalf("rewind left %s: %v", id, err)
				}
			}
		}) {
			// The next permutation needs the previous rewind to have succeeded.
			break
		}
	}
}

// A protected path in the first task must neither block the second task
// nor become part of the checkpoint for the files that actually changed.
func TestWorktreeProtectedBatchAndRewind(t *testing.T) {
	for _, scenario := range []string{
		"unstaged-delete", "staged-delete", "staged-and-edited-rename",
		"untracked-rename", "staged-add-delete", "late-mixed-eol",
	} {
		t.Run(scenario, func(t *testing.T) {
			b := newWorktreeTestBot(t)
			sid := b.EnsureSessionIdentity()
			ctx := t.Context()
			const draft = "draft.ini"
			const limits = "limits.ini"
			const base = "min=2\r\n# keep\r\nmax=8\r\n"
			const merged = "min=4\r\n# keep\r\nmax=12\r\n"
			writeWorkspaceFile(t, ".gitattributes", "limits.ini text eol=crlf\ndraft.ini text eol=lf\n")
			writeWorkspaceFile(t, limits, base)
			if scenario != "untracked-rename" && scenario != "staged-add-delete" {
				writeWorkspaceFile(t, draft, "base\nlimit=4\n")
			}
			batchGit(t, "add", ".")
			batchGit(t, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
			before := "local\nlimit=4\n"
			if strings.HasPrefix(scenario, "staged") {
				writeWorkspaceFile(t, draft, before)
				batchGit(t, "add", draft)
			}
			if scenario == "staged-and-edited-rename" {
				before = "local\n# 草稿\nlimit=4\n"
			}
			if scenario != "late-mixed-eol" {
				writeWorkspaceFile(t, draft, before)
			}
			index := batchGit(t, "ls-files", "--stage")
			ids := []string{"cleanup", "tune"}
			conflicts := "[\"draft.ini\"]"
			for _, id := range ids {
				task, err := worktree.Acquire(sid, id)
				testutil.Check(t, err)
				info, err := task.OpenSnapshot(ctx, b.cwd, id)
				testutil.Cleanup(t, task.Close)
				testutil.Check(t, err)
				update := strings.Replace(base, "max=8", "max=12", 1)
				if id == "cleanup" {
					path := filepath.Join(info.Path, draft)
					switch {
					case strings.HasSuffix(scenario, "-rename"):
						testutil.Check(t, os.Rename(path, filepath.Join(info.Path, "moved.ini")))
						conflicts = "[\"draft.ini\" \"moved.ini\"]"
					case scenario == "late-mixed-eol":
						writeWorkspaceFile(t, path, "base\nlimit=7\n")
					default:
						testutil.Check(t, os.Remove(path))
					}
					update = strings.Replace(base, "min=2", "min=4", 1)
				}
				writeWorkspaceFile(t, filepath.Join(info.Path, limits), update)
				writeWorkspaceFile(t, filepath.Join(info.Path, id+".txt"), id+"\n")
			}
			args := map[string]any{"task_ids": ids}
			review, err := (&worktreeTool{bot: b, name: "worktree_diff"}).Execute(ctx, args)
			testutil.Check(t, err)
			header, _, _ := strings.Cut(review.Text, "\n")
			args["patch_id"] = strings.TrimPrefix(header, "patch_id=")
			if scenario == "late-mixed-eol" {
				before = "base\r\nlimit=4\n"
				writeWorkspaceFile(t, draft, before)
			}
			cp := b.sessions.checkpoints
			turn, err := cp.BeginMessage(sid, "merge protected batch")
			testutil.Check(t, err)
			out, err := (&worktreeTool{bot: b, name: "worktree_apply"}).Execute(ctx, args)
			testutil.Check(t, cp.Finish(sid))
			want := "cleanup partially applied: patch preflight failed: conflicting paths " + conflicts + "\ntune applied"
			if !out.WorkspaceChanged || !errors.Is(err, worktree.ErrApplyCheck) || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("batch result: %+v %v", out, err)
			}
			checkBatchFile(t, draft, before)
			checkBatchFile(t, limits, merged)
			for _, id := range ids {
				checkBatchFile(t, id+".txt", id+"\n")
			}
			if _, err := os.Lstat("moved.ini"); !os.IsNotExist(err) || batchGit(t, "ls-files", "--stage") != index {
				t.Fatalf("rename leaked or staging changed: %v", err)
			}
			// A subsequent user edit to a delivered file must stop the whole
			// rewind. An edit to the skipped file must not stop a retry.
			writeWorkspaceFile(t, draft, before+"# later\n")
			writeWorkspaceFile(t, "tune.txt", "edited\n")
			if _, err := cp.Rewind(sid, turn); err == nil {
				t.Fatal("rewound over a new user edit")
			}
			checkBatchFile(t, "tune.txt", "edited\n")
			checkBatchFile(t, "cleanup.txt", "cleanup\n")
			checkBatchFile(t, limits, merged)
			writeWorkspaceFile(t, "tune.txt", "tune\n")
			result, err := cp.Rewind(sid, turn)
			testutil.Check(t, err)
			testutil.Check(t, cp.AcknowledgeRecovered(sid, result.RewindID))
			checkBatchFile(t, draft, before+"# later\n")
			checkBatchFile(t, limits, base)
			if batchGit(t, "ls-files", "--stage") != index {
				t.Fatal("rewind changed staging")
			}
			for _, path := range []string{"cleanup.txt", "tune.txt", "moved.ini"} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("unexpected %s after rewind: %v", path, err)
				}
			}
		})
	}
}

func TestWorktreeBatchReportsAllUnavailableTasks(t *testing.T) {
	b := newWorktreeTestBot(t)
	_ = b.EnsureSessionIdentity()
	tool := &worktreeTool{bot: b, name: "worktree_diff"}
	_, err := tool.Execute(t.Context(), map[string]any{"task_ids": []any{"missing-a", "missing-b"}})
	if err == nil {
		t.Fatal("expected unavailable worktree error")
	}
	for _, want := range []string{"missing-a", "missing-b", "Exclude unavailable task_ids"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}
}

func TestWorktreeDiffDiagnosesSingleVsBatchCursor(t *testing.T) {
	b := newWorktreeTestBot(t)
	sid := b.EnsureSessionIdentity()
	ctx := t.Context()
	writeWorkspaceFile(t, "base.txt", "base\n")
	batchGit(t, "add", "base.txt")
	batchGit(t, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")

	lease, err := worktree.Acquire(sid, "big")
	testutil.Check(t, err)
	info, err := lease.Open(ctx, b.cwd, "big", false)
	testutil.Check(t, err)
	writeWorkspaceFile(t, filepath.Join(info.Path, "big.txt"), strings.Repeat("line of diff output\n", 1500))
	testutil.Check(t, lease.Close())

	diffTool := &worktreeTool{bot: b, name: "worktree_diff"}
	batchFirst, err := diffTool.Execute(ctx, map[string]any{"task_ids": []any{"big"}})
	testutil.Check(t, err)
	header, _, _ := strings.Cut(batchFirst.Text, "\n")
	batchCursor := strings.TrimPrefix(header, "next_cursor=")
	if batchCursor == "" || batchCursor == header {
		t.Fatalf("expected paginated batch cursor, got %q", header)
	}
	_, err = diffTool.Execute(ctx, map[string]any{"task_id": "big", "cursor": batchCursor})
	if err == nil || !strings.Contains(err.Error(), `task_ids=["big"]`) {
		t.Fatalf("expected batch-format cursor diagnostic, got: %v", err)
	}

	singleFirst, err := diffTool.Execute(ctx, map[string]any{"task_id": "big"})
	testutil.Check(t, err)
	header, _, _ = strings.Cut(singleFirst.Text, "\n")
	singleCursor := strings.TrimPrefix(header, "next_cursor=")
	if singleCursor == "" || singleCursor == header {
		t.Fatalf("expected paginated single cursor, got %q", header)
	}
	_, err = diffTool.Execute(ctx, map[string]any{"task_ids": []any{"big"}, "cursor": singleCursor})
	if err == nil || !strings.Contains(err.Error(), `task_id="big"`) {
		t.Fatalf("expected single-format cursor diagnostic, got: %v", err)
	}
}

func TestForegroundSnapshotIsolation(t *testing.T) {
	b := newWorktreeTestBot(t)
	sid := b.EnsureSessionIdentity()
	ctx := t.Context()
	writeWorkspaceFile(t, "committed.txt", "base\n")
	batchGit(t, "add", "committed.txt")
	batchGit(t, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	writeWorkspaceFile(t, "untracked.js", "export const draft = 1\n")

	profile, err := b.ext.AgentProfile("builtin/coder")
	testutil.Check(t, err)
	cfg := delegation.ForegroundConfig(b.getAgent(), "snap-task")
	cfg.SessionID = sid
	cfg.Profile = profile
	spec := taskbridge.TaskSpec{Profile: "builtin/coder", Isolation: "snapshot"}
	_, err = foregroundProfile(ctx, b.ext, sid, &spec)
	testutil.Check(t, err)
	if spec.Isolation != "worktree" {
		t.Fatalf("normalized isolation = %q, want worktree", spec.Isolation)
	}
	child, err := session.OpenSubagent(sid, "snap-task", b.cwd, false)
	testutil.Check(t, err)
	t.Cleanup(func() { testutil.Check(t, child.Close()) })
	reg, isolated, err := openForegroundTools(ctx, b.toolbox.Registry, &cfg, spec, true, b.cwd, catalog.ToolboxConfig{})
	testutil.Check(t, err)
	t.Cleanup(func() { testutil.Check(t, isolated.Close()) })
	if !isolated.info.Snapshot {
		t.Fatal("expected snapshot checkout")
	}
	data, err := os.ReadFile(filepath.Join(isolated.info.Path, "untracked.js"))
	if err != nil || string(data) != "export const draft = 1\n" {
		t.Fatalf("snapshot missing untracked file: %q %v", data, err)
	}
	testutil.Check(t, prepareForegroundWorkspace(child, &cfg, reg, isolated, b.home))
	if err := child.Begin(profile.Name, "test snapshot", nil, "snap"); err != nil {
		t.Fatal(err)
	}
	meta := child.Snapshot().Subagent
	if meta == nil || meta.WorkspaceKind != "snapshot" || meta.Isolation != "worktree" || meta.WorkspaceBase != isolated.info.Base {
		t.Fatalf("unexpected staged metadata: %+v", meta)
	}
	// Verify resume keeps snapshot kind without re-creating a snapshot.
	testutil.Check(t, isolated.Close())
	_, resumed, err := openForegroundTools(ctx, b.toolbox.Registry, &cfg, taskbridge.TaskSpec{Profile: profile.Name, Isolation: "worktree", ResumeID: "snap-task"}, false, b.cwd, catalog.ToolboxConfig{})
	testutil.Check(t, err)
	t.Cleanup(func() { testutil.Check(t, resumed.Close()) })
	if !resumed.info.Snapshot {
		t.Fatal("expected resumed checkout to stay snapshot")
	}
	testutil.Check(t, prepareForegroundWorkspace(child, &cfg, reg, resumed, b.home))
}
