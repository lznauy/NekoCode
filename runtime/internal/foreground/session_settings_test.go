package foreground

import (
	"context"
	"errors"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestSessionSettingsValidateOnceBeforeChangingPermissions(t *testing.T) {
	failure := errors.New("invalid model selection")
	attempts := 0
	r := New(&testBot{}, api.ServiceGroups{
		Models: api.ModelsServices{
			SelectSessionModel: func(model string, effort *string) (api.ModelSelection, error) {
				attempts++
				if model != "new" || effort == nil || *effort != "invalid" {
					t.Fatal("model and effort must be validated together")
				}
				return api.ModelSelection{}, failure
			},
		},
		Permissions: api.PermissionsServices{SetFullAccess: func(bool) { t.Fatal("changed permissions on failure") }},
	})
	defer testutil.Cleanup(t, r.Close)
	err := r.ApplySessionSettings(SessionSettings{Model: "new", ReasoningEffort: "invalid", FullAccess: true})
	if !errors.Is(err, failure) || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
}

func TestSessionSettingsRejectUnsupportedAndBusy(t *testing.T) {
	r := New(&testBot{}, api.ServiceGroups{})
	defer testutil.Cleanup(t, r.Close)
	if err := r.ApplySessionSettings(SessionSettings{}); err == nil {
		t.Fatal("unsupported operation accepted")
	}
	// Install lightweight functions to exercise the common mutation gate.
	r.services.Models.SelectSessionModel = func(string, *string) (api.ModelSelection, error) {
		t.Fatal("busy operation changed model")
		return api.ModelSelection{}, nil
	}
	r.services.Permissions.SetFullAccess = func(bool) {}
	r.turn.status = core.RunRunning
	if err := r.ApplySessionSettings(SessionSettings{}); err == nil {
		t.Fatal("busy operation accepted")
	}
	r.turn.status = core.RunIdle
}

func TestSessionSettingsExcludeRunStartup(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := New(&testBot{}, api.ServiceGroups{
		Models: api.ModelsServices{
			SelectSessionModel: func(string, *string) (api.ModelSelection, error) {
				close(entered)
				<-release
				return api.ModelSelection{}, nil
			},
		},
		Permissions: api.PermissionsServices{
			PermissionMode: func() string { return "manual" },
			SetFullAccess:  func(bool) {},
		},
	})
	defer testutil.Cleanup(t, r.Close)
	changed := make(chan error, 1)
	go func() { changed <- r.ApplySessionSettings(SessionSettings{Model: "new"}) }()
	<-entered
	started := make(chan error, 1)
	go func() {
		id, err := r.StartRun(context.Background(), core.Input{Text: "run"})
		if err == nil {
			err = r.WaitRun(context.Background(), id)
		}
		started <- err
	}()
	select {
	case err := <-started:
		close(release)
		t.Fatalf("run bypassed mutation: %v", err)
	default:
	}
	close(release)
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
}
