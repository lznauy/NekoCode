package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/command"
	"nekocode/internal/config"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
)

func TestMenuCallbacksCanReadBotState(t *testing.T) {
	b := &Bot{cmd: command.New(command.Deps{}), cfg: &config.Config{}}
	b.cmd.RegisterMenu("model", func(context.Context, string) (protocol.CommandMenu, bool) {
		if !b.mu.TryLock() {
			t.Fatal("menu callback holds the bot lock across lookups")
		}
		b.mu.Unlock()
		b.CurrentModel()
		return protocol.CommandMenu{Title: "ready"}, true
	})
	if menu, ok := b.CommandMenu(t.Context(), "/model"); !ok || menu.Title != "ready" {
		t.Fatalf("reentrant menu = %+v, %v", menu, ok)
	}
}

func TestPermissionMenuShowsAutoOnlyWhenJevIsAvailable(t *testing.T) {
	b := &Bot{}
	b.cmd = command.New(command.Deps{
		PermissionOptions: b.permissionOptions,
		SetPermissionMode: b.SetPermissionMode,
	})
	menu, ok := b.CommandMenu(context.Background(), "/permission")
	if !ok || len(menu.Items) != 2 {
		t.Fatalf("menu without Jev = %+v, %v", menu, ok)
	}
	b.permissions.reload(availableRiskJudge{})
	menu, ok = b.CommandMenu(context.Background(), "/permission")
	if !ok || len(menu.Items) != 3 || menu.Items[1].Value != "/permission auto" {
		t.Fatalf("menu with Jev = %+v, %v", menu, ok)
	}
}

func TestWorktreeMenuDrivesDynamicTaskCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{sessions: sessionState{store: session.New(t.TempDir())}}
	parser := command.NewParser()
	b.registerWorktreeCommands(parser)
	b.registerCommandMenus(parser)

	root, ok := parser.Menu(t.Context(), "/worktree")
	if !ok || len(root.Items) != 3 {
		t.Fatalf("worktree root menu = %+v, %v", root, ok)
	}
	wantRoot := []string{"/worktree list", "/worktree list --all", "/worktree prune"}
	for i, item := range root.Items {
		if item.Value != wantRoot[i] || !item.Submit {
			t.Fatalf("root item %d = %+v", i, item)
		}
	}

	for _, action := range []string{"diff", "verify", "apply", "remove"} {
		menu, ok := parser.Menu(t.Context(), "/worktree "+action)
		if !ok || len(menu.Items) != 0 || menu.Empty == "" {
			t.Fatalf("empty %s menu = %+v, %v", action, menu, ok)
		}
	}

	writeWorktreeMenuFixture(t, b.sessions.store.CurrentID(), "first")
	writeWorktreeMenuFixture(t, b.sessions.store.CurrentID(), "second")
	writeWorktreeMenuFixture(t, "another-session", "other")
	root, ok = parser.Menu(t.Context(), "/worktree")
	if !ok || len(root.Items) != 5 || root.Items[0].Value != "/worktree diff first" || len(root.Items[1].Actions) != 4 || root.Items[1].Actions[2].Value != "/worktree apply second" {
		t.Fatalf("task panel = %+v", root)
	}

	for _, action := range []string{"diff", "verify", "apply", "remove"} {
		menu, ok := parser.Menu(t.Context(), "/worktree "+action)
		wantItems := 2
		if action == "remove" {
			wantItems = 4
		}
		if !ok || len(menu.Items) != wantItems {
			t.Fatalf("%s task menu = %+v, %v", action, menu, ok)
		}
		for i, item := range menu.Items {
			taskID := []string{"first", "second"}[i/2]
			if action != "remove" {
				taskID = []string{"first", "second"}[i]
			}
			want := "/worktree " + action + " " + taskID
			if action == "remove" && i%2 == 1 {
				want += " --discard"
				if !strings.Contains(item.Description, "WARNING") {
					t.Fatalf("discard item lacks warning: %+v", item)
				}
			}
			if item.Value != want || !item.Submit {
				t.Fatalf("%s item %d = %+v, want value %q and submit", action, i, item, want)
			}
		}
	}

	for _, input := range []string{
		"/worktree list", "/worktree diff first", "/worktree apply custom-id",
		"/worktree remove first", "/worktree remove first --discard", "/worktree unknown",
	} {
		if menu, ok := parser.Menu(t.Context(), input); ok {
			t.Fatalf("direct input %q opened menu %+v", input, menu)
		}
	}
	response, cmdErr := parser.Parse("/worktree list").Execute(t.Context())
	if cmdErr != nil || response.Action != protocol.CommandHandled || !strings.Contains(response.Output, "first") || !strings.Contains(response.Output, "second") || strings.Contains(response.Output, "other") {
		t.Fatalf("worktree list output = %q, %v", response.Output, cmdErr)
	}
	response, cmdErr = parser.Parse("/worktree list --all").Execute(t.Context())
	if cmdErr != nil || response.Action != protocol.CommandHandled || !strings.Contains(response.Output, "another-session/other  session=missing") {
		t.Fatalf("global inventory = %q", response.Output)
	}
}

func TestWorkspaceMenuValuesAndDirectArguments(t *testing.T) {
	b := &Bot{}
	parser := command.NewParser()
	b.registerWorkspaceCommands(parser)
	b.registerCommandMenus(parser)

	menu, ok := parser.Menu(t.Context(), "/workspace")
	if !ok || len(menu.Items) != 2 {
		t.Fatalf("workspace menu = %+v, %v", menu, ok)
	}
	if item := menu.Items[0]; item.Label != "查看配置" || item.Value != "/workspace" || !item.Submit {
		t.Fatalf("workspace view item = %+v", item)
	}
	if item := menu.Items[1]; item.Label != "reload" || item.Value != "/workspace reload" || !item.Submit {
		t.Fatalf("workspace reload item = %+v", item)
	}
	response, cmdErr := parser.Parse(menu.Items[0].Value).Execute(t.Context())
	if cmdErr != nil || response.Action != protocol.CommandHandled || response.Output != "No project configuration loaded." {
		t.Fatalf("workspace view output = %q, %v", response.Output, cmdErr)
	}
	for _, input := range []string{"/workspace reload", "/workspace unexpected"} {
		if menu, ok := parser.Menu(t.Context(), input); ok {
			t.Fatalf("direct input %q opened menu %+v", input, menu)
		}
	}
}

func writeWorktreeMenuFixture(t *testing.T, sessionID, taskID string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".nekocode", "worktrees", sessionID, taskID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(worktree.Info{TaskID: taskID, Path: filepath.Join(dir, "repo")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
