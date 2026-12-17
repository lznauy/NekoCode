package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	rt "nekocode/runtime"
)

type disconnectAuditBackend struct {
	*fakeBackend
	live *rt.Runtime
}

func (b *disconnectAuditBackend) StartRun(c context.Context, i rt.Input) (rt.RunID, error) {
	return b.live.StartRun(c, i)
}
func (b *disconnectAuditBackend) CancelRun(c context.Context, id rt.RunID) error {
	return b.live.CancelRun(c, id)
}
func (b *disconnectAuditBackend) WaitRun(c context.Context, id rt.RunID) error {
	return b.live.WaitRun(c, id)
}
func (b *disconnectAuditBackend) Events(c context.Context, f rt.EventFilter) (<-chan rt.Event, error) {
	return b.live.Events(c, f)
}
func (b *disconnectAuditBackend) ReplaceMCPServers(c context.Context, s string, v []rt.MCPServerSpec) error {
	return b.live.ReplaceMCPServers(c, s, v)
}
func (b *disconnectAuditBackend) ApplySessionSettings(v rt.SessionSettings) error {
	return b.live.ApplySessionSettings(v)
}
func (b *disconnectAuditBackend) SelectSessionModel(name string, effort *string) (rt.ModelSelection, error) {
	return b.live.SelectSessionModel(name, effort)
}

func TestDisconnectWaitsBeforeRestoringRuntimeConfig(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	replaced := 0
	active, effort, full := "original", "low", false
	live := rt.New(rt.RunnerFunc(func(c context.Context, _ string, _ rt.RunHost) (string, error) {
		close(started)
		<-c.Done()
		<-release
		return "", c.Err()
	}), rt.ServiceGroups{
		Models: rt.ModelsServices{
			ModelOptions: func() ([]rt.ModelOption, string) { return []rt.ModelOption{{Name: "original"}, {Name: "acp"}}, active },
			CurrentModel: func() rt.ModelSelection { return rt.ModelSelection{Model: active, ReasoningEffort: effort} },
			SelectSessionModel: func(name string, value *string) (rt.ModelSelection, error) {
				if name != "" {
					active = name
				}
				if value != nil {
					effort = *value
				}
				return rt.ModelSelection{Model: active, ReasoningEffort: effort}, nil
			},
		},
		Permissions: rt.PermissionsServices{PermissionMode: func() string {
			if full {
				return "full"
			}
			return "manual"
		}, SetFullAccess: func(v bool) { full = v }},
		MCP: rt.MCPServices{ReplaceMCPServers: func(context.Context, string, []rt.MCPServerSpec) error { replaced++; return nil }}})
	defer testutil.Cleanup(t, live.Close)
	b := &disconnectAuditBackend{fakeBackend: &fakeBackend{current: "session-1"}, live: live}
	s := &server{backend: b, cwd: "/workspace", activeMCPSession: "session-1", defaultConfig: rt.SessionSettings{Model: "original", ReasoningEffort: "low"}, bindings: map[string]sessionBinding{"session-1": {settings: rt.SessionSettings{Model: "acp", ReasoningEffort: "high", FullAccess: true}}}, conn: newConnection(&strings.Builder{})}
	if err := s.applySessionConfig("session-1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.prompt(ctx, json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"hello"}]}`), func() {})
	}()
	<-started
	cancel()
	select {
	case <-done:
		close(release)
		t.Fatal("prompt returned before runtime settled")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("prompt did not settle")
	}
	err := s.cleanup()
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if replaced != 1 || active != "original" || effort != "low" || full {
		t.Fatalf("configuration not restored: MCP=%d model=%s effort=%s full=%v", replaced, active, effort, full)
	}
}
