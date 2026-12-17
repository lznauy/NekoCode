package standard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"nekocode/internal/config"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	rt "nekocode/runtime"
	"nekocode/session"
)

func TestGoalStartsWhileAnotherWindowOwnsAnExternalRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	t.Chdir(project)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A model failure ends the goal without scheduling further turns.
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer server.Close()
	external := t.TempDir()
	cfg := config.Config{Workspaces: []config.WorkspaceConfig{{Path: external, Access: "read-write"}}, Active: "local/test", Providers: []config.ProviderConfig{{Name: "local", Protocol: "openai", APIKey: "test", BaseURL: server.URL, Models: []config.ModelDefinition{{Name: "test", Model: "gpt-4o"}}}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	engine, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, engine.Close)
	manager := session.New(project)
	old := manager.StartNew()
	old.Goal = &session.Goal{Objective: "Original goal", Status: "paused"}
	if err = manager.Save(old); err != nil {
		t.Fatal(err)
	}
	if err = engine.ResumeSession(old.ID); err != nil {
		t.Fatal(err)
	}
	lease, err := filelock.WorkspaceWriter(filepath.Join(fs.NekocodeDataDir("sessions"), "other", "background.json"), external)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id, err := engine.StartRun(ctx, rt.Input{Text: "/goal replacement", ScheduleGoalContinuations: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = engine.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	view, ok := engine.LookupRun(id)
	if !ok || view.Status != rt.RunFailed || !view.InputAccepted || view.Error == filelock.ErrWorkspaceBusy.Error() {
		t.Fatalf("goal failed to enter the model: %+v", view)
	}
	saved, err := manager.Load(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Goal == nil || saved.Goal.Objective != "replacement" {
		t.Fatalf("replacement goal missing: %+v", saved.Goal)
	}
}
