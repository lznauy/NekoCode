package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"nekocode/protocol"
	"nekocode/util/filelock"
)

func TestSetupMenuAndRootDiscovery(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/.well-known/agent-card.json" {
			t.Errorf("wrong Card path %q", r.URL.Path)
		}
		fmt.Fprintf(w, `{"name":"Remote review","supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/work"}]}`, r.Host)
	}))
	defer srv.Close()
	m := New(t.TempDir(), nil, nil)
	menu, ok := m.Menu(t.Context(), nil)
	if !ok || menu.Items[0].Value != "/a2a setup" {
		t.Fatalf("empty setup menu: %+v", menu)
	}
	if out := m.Command(t.Context(), []string{"setup"}); !strings.Contains(out, m.path()) || !strings.Contains(out, "base_url") {
		t.Fatal(out)
	}
	if _, err := os.Stat(m.path()); !os.IsNotExist(err) {
		t.Fatal("setup unexpectedly wrote configuration")
	}
	configure(t, m, map[string]agentConfig{"review": {BaseURL: srv.URL + "/"}})
	menu, ok = m.Menu(t.Context(), []string{"check"})
	if !ok || len(menu.Items) != 1 || !menu.Items[0].Submit || !strings.HasPrefix(menu.Items[0].Value, "/a2a check review "+menuRevisionFlag) || requests.Load() != 0 {
		t.Fatalf("check menu: %+v requests=%d", menu, requests.Load())
	}
	if out := m.Command(t.Context(), strings.Fields(menu.Items[0].Value)[1:]); !strings.Contains(out, "Remote review") || requests.Load() != 1 {
		t.Fatal(out)
	}
	for _, cfg := range []agentConfig{{BaseURL: srv.URL, CardURL: srv.URL + "/card"}, {BaseURL: srv.URL + "/proxy"}, {BaseURL: "http://peer.internal"}} {
		data, _ := json.Marshal(map[string]any{"agents": map[string]agentConfig{"invalid": cfg}})
		if err := os.WriteFile(m.path(), data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.Reload(t.Context()); err == nil || m.agents["review"].CardURL != srv.URL+"/.well-known/agent-card.json" {
			t.Fatalf("bad config applied: %+v", cfg)
		}
	}
}

func TestEnableDisableConfirmationIsSilentForStatusUIClients(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	cfg := agentConfig{BaseURL: "https://agent.example.com"}
	configure(t, m, map[string]agentConfig{"acorn": cfg})

	ctx := protocol.WithCommandStatusDisplay(context.Background())
	if got := m.Command(ctx, []string{"disable", "acorn"}); got != "" {
		t.Fatalf("status UI got redundant confirmation %q", got)
	}
	if got := m.Command(context.Background(), []string{"enable", "acorn"}); got != "acorn 已启用。" {
		t.Fatalf("text client confirmation = %q", got)
	}
}

func TestSavedTasksPickerAndToolAfterRestart(t *testing.T) {
	owner := "first"
	m := New(t.TempDir(), func() string { return owner }, nil)
	ctx := t.Context()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/card":
			fmt.Fprintf(w, `{"name":"peer","supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/service"}]}`, r.Host)
		case "/service/tasks/remote":
			fmt.Fprint(w, `{"id":"remote","contextId":"context","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"artifactId":"result","parts":[{"text":"reviewed diff"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	configure(t, m, map[string]agentConfig{"review": {CardURL: srv.URL + "/card"}})
	dir := filepath.Join(m.home, "sessions", owner, "a2a")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for i := 0; i < recentTaskLimit+1; i++ {
		ref := uuid.NewString()
		refs = append(refs, ref)
		path := filepath.Join(dir, ref+".json")
		content := fmt.Sprintf(`{"agent":"review","credential_binding":%q,"card_url":"%s/card","endpoint":{"url":"%s/service","protocolBinding":"HTTP+JSON","protocolVersion":"1.0"},"task_id":"remote","context_id":"context"}`, agentConfig{}.credentialBinding(), srv.URL, srv.URL)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		ts := time.Unix(1700000000+int64(i), 0)
		if err := os.Chtimes(path, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	for _, corrupt := range []string{"{", "{}"} {
		if err := os.WriteFile(filepath.Join(dir, uuid.NewString()+".json"), []byte(corrupt), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m = New(m.home, m.session, nil)
	menu, ok := m.Menu(ctx, []string{"tasks"})
	last := refs[len(refs)-1]
	if !ok || !strings.Contains(menu.Title, "已跳过 2 条") || len(menu.Items) != recentTaskLimit || menu.Items[0].Value != "/a2a status "+last || !menu.Items[0].Submit {
		t.Fatalf("task menu: %+v", menu)
	}
	tool := TaskTool{Manager: m}
	list, err := tool.Execute(ctx, map[string]any{"action": "list"})
	if err != nil || !strings.Contains(list.Text, last) || strings.Contains(list.Text, refs[0]) {
		t.Fatalf("%s: %v", list.Text, err)
	}
	if calls.Load() != 0 {
		t.Fatal("opening task list contacted remote")
	}
	if got := m.Command(ctx, []string{"status", last}); !strings.Contains(got, "reviewed diff") || !strings.Contains(got, "COMPLETED") {
		t.Fatal(got)
	}
	owner = "second"
	menu, _ = m.Menu(ctx, []string{"tasks"})
	if len(menu.Items) != 0 || menu.Empty == "" {
		t.Fatal("showed tasks from another session")
	}
	owner = ""
	list, err = tool.Execute(ctx, map[string]any{"action": "list"})
	if err != nil || list.Text != "[]" {
		t.Fatalf("fresh session: %s %v", list.Text, err)
	}
}

func TestAgentSwitchBlocksRemoteOperationsAndPreservesRef(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/card":
			fmt.Fprintf(w, `{"name":"peer","supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/service"}]}`, r.Host)
		case "/service/message:send":
			fmt.Fprint(w, `{"task":{"id":"one","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}}`)
		case "/service/tasks/one":
			fmt.Fprint(w, `{"id":"one","contextId":"ctx","status":{"state":"TASK_STATE_WORKING"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL + "/card"}})
	task, err := m.run(ctx, "send", "peer", "", "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	set := func(enabled bool) {
		data := fmt.Sprintf(`{"agents":{"peer":{"enabled":%t,"card_url":%q}}}`, enabled, srv.URL+"/card")
		if err := os.WriteFile(m.path(), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	set(false)
	start := calls.Load()
	for _, action := range []string{"status", "reply", "cancel"} {
		if _, err := m.run(ctx, action, "", task.Ref, "", nil); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if _, err := m.run(ctx, "send", "peer", "", "work", nil); err == nil {
		t.Fatal("disabled dispatch")
	}
	if got := m.Command(ctx, []string{"check", "peer"}); !strings.Contains(got, "disabled") {
		t.Fatal(got)
	}
	if got := m.Command(ctx, nil); !strings.Contains(got, "peer") || !strings.Contains(got, "已停用") {
		t.Fatal(got)
	}
	tool := CatalogTool{Manager: m}
	inventory, err := tool.Execute(ctx, nil)
	if err != nil || strings.Contains(inventory.Text, "peer") {
		t.Fatalf("catalog: %v %v", inventory, err)
	}
	menu, _ := m.Menu(ctx, []string{"check"})
	if len(menu.Items) != 0 || calls.Load() != start {
		t.Fatalf("menu=%v calls=%d", menu, calls.Load())
	}
	set(true)
	if _, err := m.run(ctx, "status", "", task.Ref, "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckBoundsAndRedactsCardOutput(t *testing.T) {
	const secret = "synthetic-A2A-display-secret-251"
	t.Setenv("A2A_DISPLAY_TEST", secret)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"name":%q,"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/service"}]}`, secret+strings.Repeat("x", 10000), r.Host)
	}))
	defer srv.Close()
	m := New(t.TempDir(), nil, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL, TokenEnv: "A2A_DISPLAY_TEST"}})
	if got := m.Command(t.Context(), []string{"check", "peer"}); strings.Contains(got, secret) || len(got) > 8192 || !strings.Contains(got, "任务端点") {
		t.Fatalf("unsafe check output, length=%d", len(got))
	}
}

func TestTaskDirectoryRejectsLinkedNamespaces(t *testing.T) {
	for _, component := range []string{"session", "a2a"} {
		t.Run(component, func(t *testing.T) {
			m := New(t.TempDir(), func() string { return "one" }, nil)
			sessions := filepath.Join(m.home, "sessions")
			target := filepath.Join(sessions, "two", "a2a")
			if err := os.MkdirAll(target, 0700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(sessions, "one")
			dest := "two"
			if component == "a2a" {
				if err := os.MkdirAll(link, 0700); err != nil {
					t.Fatal(err)
				}
				link = filepath.Join(link, "a2a")
				dest = filepath.Join("..", "two", "a2a")
			}
			if err := os.Symlink(dest, link); err != nil {
				t.Skip(err)
			}
			if _, _, err := m.recentTasks(t.Context()); err == nil {
				t.Fatal("accepted linked task directory")
			}
		})
	}
}

func TestMenuSwitchPersistsLatestDefinitions(t *testing.T) {
	ctx := t.Context()
	m := New(t.TempDir(), nil, nil)
	configure(t, m, map[string]agentConfig{"review": {BaseURL: "https://review.example"}})
	// An editor changed another alias since the running manager last reloaded.
	original := `{"agents":{"review":{"base_url":"https://review.example","description":"审查代码"},"other":{"card_url":"https://other.example/card"}}}`
	if err := os.WriteFile(m.path(), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	hasAction := func(command string) bool {
		menu, _ := m.Menu(ctx, nil)
		for _, item := range menu.Items {
			for _, action := range item.Actions {
				if strings.HasPrefix(action.Value, command+" "+menuRevisionFlag) {
					return true
				}
			}
		}
		return false
	}
	menu, _ := m.Menu(ctx, nil)
	row := menu.Items[0]
	if len(menu.Items) != 4 || row.Label != "review" || row.Tag != "已启用" || len(row.Actions) != 2 || !strings.HasPrefix(row.Value, "/a2a disable review "+menuRevisionFlag) ||
		row.Actions[0].Value != row.Value || !strings.HasPrefix(row.Actions[0].Value, "/a2a disable review "+menuRevisionFlag) || !strings.HasPrefix(row.Actions[1].Value, "/a2a check review "+menuRevisionFlag) {
		t.Fatalf("enabled agent row: %+v", menu.Items)
	}
	m.Command(ctx, strings.Fields(row.Actions[0].Value)[1:])
	if _, live := m.agents["other"]; live {
		t.Fatal("toggling review activated another peer added on disk")
	}
	if err := m.setEnabled(ctx, "other", false, ""); err == nil {
		t.Fatal("a newly added peer was accepted without a reload")
	}
	m = New(m.home, nil, nil)
	if m.loadErr != nil || !hasAction("/a2a enable review") || !hasAction("/a2a check other") {
		t.Fatalf("lost settings: %s", m.Command(ctx, nil))
	}
	menu, _ = m.Menu(ctx, nil)
	for _, item := range menu.Items {
		if item.Label == "review" && (item.Tag != "已停用" || len(item.Actions) != 1 || !strings.Contains(item.Description, "审查代码")) {
			t.Fatalf("disabled agent row: %+v", item)
		}
	}
	if hasAction("/a2a check review") || hasAction("/a2a disable review") {
		t.Fatal("disabled agent exposes an unavailable action")
	}
	if got := m.Command(ctx, []string{"enable", "review"}); got != "review 已启用。" || !hasAction("/a2a check review") {
		t.Fatal(got)
	}
	data, err := os.ReadFile(m.path())
	if err != nil || strings.Contains(string(data), "/.well-known") || !strings.Contains(string(data), "base_url") {
		t.Fatalf("rewrote discovered URL: %s %v", data, err)
	}
	if err := os.WriteFile(m.path(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	m.Command(ctx, []string{"disable", "review"})
	if data, _ := os.ReadFile(m.path()); string(data) != "{" || hasAction("/a2a check review") {
		t.Fatal("overwrote invalid configuration")
	}
}

func TestFailedReloadRequiresFullReloadBeforeToggle(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	ctx := t.Context()
	configure(t, m, map[string]agentConfig{"keep": {BaseURL: "https://keep.example"}, "removed": {BaseURL: "https://removed.example"}})
	if err := os.WriteFile(m.path(), []byte(`{"agents":{"keep":{"legacy_jsonrpc":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if m.Reload(ctx) == nil {
		t.Fatal("invalid configuration accepted")
	}
	menu, _ := m.Menu(ctx, []string{"check"})
	if len(menu.Items) != 0 || !strings.Contains(menu.Empty, "legacy_jsonrpc") || !strings.Contains(menu.Empty, "/a2a reload") {
		t.Errorf("invalid configuration presented as available: %+v", menu)
	}
	repaired := `{"agents":{"keep":{"base_url":"https://keep.example"}}}`
	if err := os.WriteFile(m.path(), []byte(repaired), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.setEnabled(ctx, "keep", false, ""); err == nil || !strings.Contains(err.Error(), "/a2a reload") {
		t.Errorf("toggle after failed reload: %v", err)
	}
	if data, err := os.ReadFile(m.path()); err != nil || string(data) != repaired {
		t.Errorf("toggle changed repaired file: %s, %v", data, err)
	}
	if _, err := m.enabledAgent("removed"); err == nil {
		t.Error("removed agent became available")
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.enabledAgent("keep"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.enabledAgent("removed"); err == nil {
		t.Fatal("removed agent survived reload")
	}
}

func TestEmptyMenusProvideAListToJSONClients(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	for _, command := range []string{"check", "tasks"} {
		menu, ok := m.Menu(t.Context(), []string{command})
		data, err := json.Marshal(menu)
		if !ok || err != nil || !strings.Contains(string(data), `"items":[]`) || menu.Empty == "" {
			t.Errorf("empty %s menu: %s (%v)", command, data, err)
		}
	}
}

func TestInventoryShowsOneLinePerAgentAndCurrentState(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	disabled := false
	configure(t, m, map[string]agentConfig{
		"review": {BaseURL: "https://review.example", Description: "审查\n\t代码"},
		"writer": {BaseURL: "https://writer.example", Description: "写作", Enabled: &disabled},
	})
	want := m.path() + "\nreview · 已启用  审查 代码\nwriter · 已停用  写作"
	if got := m.Command(t.Context(), nil); got != want {
		t.Fatalf("inventory before enable: %q", got)
	}
	if got := m.inventory(false); got != m.path()+"\nreview  审查 代码" {
		t.Fatalf("model inventory: %q", got)
	}
	if got := m.Command(t.Context(), []string{"enable", "writer"}); got != "writer 已启用。" {
		t.Fatalf("inventory after enable: %q", got)
	}
}

func TestRejectObsoleteConfigFilename(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	if err := os.WriteFile(filepath.Join(m.home, "a2a.json"), []byte(`{"agents":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(t.Context()); err == nil || !strings.Contains(err.Error(), ".a2a.json") {
		t.Fatal(err)
	}
}

func TestAmbiguousConfigCannotBeAppliedOrRewritten(t *testing.T) {
	for _, tc := range []struct{ key, fields string }{
		{"agents", `"agents":{},"Agents":{"team":{"base_url":"https://one.example"}}`},
		{"team", `"agents":{"team":{"base_url":"https://one.example"},"team":{"base_url":"https://two.example"}}`},
		{"enabled", `"agents":{"team":{"base_url":"https://one.example","enabled":false,"Enabled":true}}`},
		{"ca_file", `"agents":{"team":{"base_url":"https://one.example","tls":{"ca_file":"first","ca_file":"second"}}}`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			m := New(t.TempDir(), nil, nil)
			configure(t, m, map[string]agentConfig{"team": {BaseURL: "https://one.example"}})
			raw := "{" + tc.fields + "}"
			if err := os.WriteFile(m.path(), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			err := m.Reload(t.Context())
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.key) || m.agents["team"].BaseURL != "https://one.example" {
				t.Fatalf("ambiguous config loaded: err=%v config=%+v", err, m.agents["team"])
			}
			m.Command(t.Context(), []string{"disable", "team"})
			got, err := os.ReadFile(m.path())
			if err != nil || string(got) != raw {
				t.Fatalf("edited ambiguous file: %q, %v", got, err)
			}
		})
	}
	agents, err := parseConfig([]byte(`{"agents":{"team":{"base_url":"https://one.example"},"TEAM":{"base_url":"https://two.example"}}}`))
	if err != nil || len(agents) != 2 {
		t.Fatalf("distinct aliases rejected: %v, %v", agents, err)
	}
}

type cancelOnConfigRead struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelOnConfigRead) Err() error {
	c.checks++
	if c.checks == 2 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCancelledReloadPreservesLastInventory(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	configure(t, m, map[string]agentConfig{"peer": {BaseURL: "https://one.example"}})
	before := m.inventory(true)
	for _, when := range []string{"before reload", "during read"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if when == "during read" {
				ctx = &cancelOnConfigRead{Context: ctx, cancel: cancel}
			} else {
				cancel()
			}
			if out := m.Command(ctx, []string{"reload"}); out != context.Canceled.Error() {
				t.Errorf("cancelled command returned %q", out)
			}
			if after := m.inventory(true); after != before {
				t.Errorf("cancelled read changed the last inventory: %s", after)
			}
		})
	}
}

func TestConcurrentSwitchesPreserveLinkedConfig(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(t.TempDir(), "agents.json")
	data := []byte(`{"agents":{"one":{"base_url":"https://one.example"},"two":{"base_url":"https://two.example"}}}`)
	if err := os.WriteFile(target, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".a2a.json")); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 2)
	for _, name := range []string{"one", "two"} {
		m := New(home, nil, nil)
		go func() { done <- m.setEnabled(t.Context(), name, false, "") }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := loadConfig(t.Context(), target)
	if err != nil || len(cfg) != 2 || cfg["one"].enabled() || cfg["two"].enabled() {
		t.Fatalf("switches not persisted: %v %v", cfg, err)
	}
	if _, err := os.Readlink(filepath.Join(home, ".a2a.json")); err != nil {
		t.Fatal(err)
	}
}

func TestTaskOwnershipAppliesToMenuActionsAndConversation(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/card" {
			fmt.Fprintf(w, `{"name":"peer","supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s/service"}]}`, r.Host)
			return
		}
		fmt.Fprint(w, `{"task":{"id":"remote","contextId":"context","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"artifactId":"result","parts":[{"text":"private report"}]}]}}`)
	}))
	defer srv.Close()
	m := New(t.TempDir(), func() string { return "owner-session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: srv.URL + "/card"}})
	role := protocol.RoleIdentity{ID: "project/reviewer", Revision: "v1"}
	owner := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: role, Mixed: true})
	bound, err := m.run(owner, "send", "peer", "", "review", nil)
	if err != nil || bound.Ref == "" {
		t.Fatalf("dispatch: %+v %v", bound, err)
	}
	legacy, err := m.run(t.Context(), "send", "peer", "", "legacy", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Restart so the menu, tool and remote context checks must use persisted ownership.
	m = New(m.home, m.session, nil)
	list, _, err := m.recentTasks(owner)
	if err != nil || len(list) != 1 || list[0].Ref != bound.Ref {
		t.Fatalf("owner list: %+v %v", list, err)
	}
	if out, err := m.run(owner, "status", "", bound.Ref, "", nil); err != nil || !out.Saved {
		t.Fatalf("owner status: %+v %v", out, err)
	}
	if _, err := m.run(owner, "status", "", legacy.Ref, "", nil); err == nil {
		t.Fatal("mixed role read unattributed report")
	}
	compatible := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: role})
	if _, err := m.run(compatible, "status", "", legacy.Ref, "", nil); err == nil {
		t.Fatal("named role accessed an unattributed task")
	}
	other := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: role.ID, Revision: "v2"}, Mixed: true})
	before := calls.Load()
	menu, _ := m.Menu(other, []string{"tasks"})
	if len(menu.Items) != 0 {
		t.Fatal(menu)
	}
	tool := TaskTool{Manager: m}
	for _, action := range []string{"status", "reply", "cancel"} {
		if _, err := tool.Execute(other, map[string]any{"action": action, "ref": bound.Ref}); err == nil {
			t.Fatalf("foreign %s accepted", action)
		}
	}
	if _, err := tool.Execute(other, map[string]any{"action": "send", "agent": "peer", "context_ref": bound.ContextRef, "text": "continue"}); err == nil {
		t.Fatal("foreign context accepted")
	}
	if calls.Load() != before {
		t.Fatal("role rejection contacted peer")
	}
}

func TestStaleMenuSwitchPreservesReconfiguredPeer(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	old := agentConfig{BaseURL: "https://one.example"}
	configure(t, m, map[string]agentConfig{"team": old})
	replaced := []byte(`{"agents":{"team":{"base_url":"https://two.example","enabled":false}}}`)
	if err := os.WriteFile(m.path(), replaced, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.setEnabled(t.Context(), "team", true, ""); err == nil || !strings.Contains(err.Error(), "/a2a reload") {
		t.Fatalf("stale switch: %v", err)
	}
	got, err := os.ReadFile(m.path())
	if err != nil || string(got) != string(replaced) {
		t.Fatal("replacement changed")
	}
	if err := m.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.setEnabled(t.Context(), "team", true, ""); err != nil {
		t.Fatal(err)
	}
}

func TestMenuActionAfterReloadStaysWithDisplayedAgent(t *testing.T) {
	for _, action := range []string{"check", "disable", "enable"} {
		t.Run(action, func(t *testing.T) {
			var requests atomic.Int32
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer peer.Close()
			m := New(t.TempDir(), nil, nil)
			enabled := action != "enable"
			cfg := agentConfig{BaseURL: "https://first.example", Enabled: &enabled}
			configure(t, m, map[string]agentConfig{"team": cfg})
			var args []string
			if action == "check" {
				args = []string{"check"}
			}
			menu, _ := m.Menu(t.Context(), args)
			row := menu.Items[0]
			value := row.Value
			if action == "disable" {
				value = row.Actions[1].Value
			}
			// Reloading a label or an unrelated agent keeps this selection valid.
			cfg.Description = "renamed"
			configure(t, m, map[string]agentConfig{"team": cfg, "writer": {BaseURL: "https://writer.example"}})
			refreshed, _ := m.Menu(t.Context(), args)
			if refreshed.Items[0].Value != row.Value || action == "disable" && refreshed.Items[0].Actions[1].Value != value {
				t.Fatal("unrelated edits invalidated the selection")
			}
			cfg.BaseURL = peer.URL
			configure(t, m, map[string]agentConfig{"team": cfg})
			original, err := os.ReadFile(m.path())
			if err != nil {
				t.Fatal(err)
			}
			out := m.Command(t.Context(), strings.Fields(value)[1:])
			got, err := os.ReadFile(m.path())
			if err != nil || string(original) != string(got) || requests.Load() != 0 || !strings.Contains(out, "重新打开 /a2a") {
				t.Fatalf("old %s action after reload: %q, requests=%d, config changed=%t, read error=%v", action, out, requests.Load(), string(original) != string(got), err)
			}
			// A directly typed command addresses the current definition.
			out = m.Command(t.Context(), []string{action, "team"})
			if action == "check" {
				if requests.Load() != 1 {
					t.Fatalf("manual check: %q, requests=%d", out, requests.Load())
				}
			} else if m.agents["team"].enabled() != (action == "enable") {
				t.Fatalf("manual %s: %q", action, out)
			}
		})
	}
}

type configLockWait struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *configLockWait) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestReloadWhileMenuSwitchWaitsForWriter(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	cfg := agentConfig{BaseURL: "https://team.example", TokenEnv: "TEAM_FIRST_TOKEN"}
	configure(t, m, map[string]agentConfig{"team": cfg})
	menu, _ := m.Menu(t.Context(), nil)
	args := strings.Fields(menu.Items[0].Actions[0].Value)[1:]
	release, err := filelock.Acquire(m.path() + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := &configLockWait{Context: ctx, waiting: make(chan struct{})}
	done := make(chan string, 1)
	go func() { done <- m.Command(wait, args) }()
	select {
	case <-wait.waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cfg.TokenEnv = "TEAM_SECOND_TOKEN"
	configure(t, m, map[string]agentConfig{"team": cfg})
	unlock()
	if out := <-done; !strings.Contains(out, "重新打开 /a2a") {
		t.Fatalf("queued switch accepted a new credential binding: %s", out)
	}
	saved, err := loadConfig(ctx, m.path())
	if err != nil || !saved["team"].enabled() || saved["team"].TokenEnv != cfg.TokenEnv {
		t.Fatalf("queued switch modified the replacement: %+v, %v", saved, err)
	}
}

func TestSwitchRejectsConfigLinkRetargetedWhileWaiting(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	first, second := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	data := []byte(`{"agents":{"team":{"base_url":"https://team.example"}}}`)
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, ".a2a.json")
	if err := os.Symlink(first, link); err != nil {
		t.Skip(err)
	}
	m := New(home, nil, nil)
	menu, _ := m.Menu(t.Context(), nil)
	originalAction := menu.Items[0].Actions[1].Value
	release, err := filelock.Acquire(first + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := &configLockWait{Context: ctx, waiting: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- m.setEnabled(wait, "team", false, "") }()
	select {
	case <-wait.waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	release()
	release = nil
	if err := <-done; err == nil || !strings.Contains(err.Error(), "configuration source changed") {
		t.Fatalf("stale target: %v", err)
	}
	if err := m.setEnabled(ctx, "team", false, ""); err == nil || !strings.Contains(err.Error(), "/a2a reload") {
		t.Fatalf("retry from the same stale window: %v", err)
	}
	for _, path := range []string{first, second} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(data) {
			t.Fatalf("changed %s", path)
		}
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if out := m.Command(ctx, strings.Fields(originalAction)[1:]); !strings.Contains(out, "重新打开 /a2a") {
		t.Fatalf("old button accepted for the new file with an identical agent: %s", out)
	}
	if err := m.setEnabled(ctx, "team", false, ""); err != nil {
		t.Fatalf("switch after reloading linked config: %v", err)
	}
	agents, err := loadConfig(ctx, second)
	if err != nil || agents["team"].enabled() {
		t.Fatalf("new target after reload: %+v, %v", agents, err)
	}
}

func TestCancelledSwitchKeepsMenuAvailableWhileAnotherWindowWrites(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	configure(t, m, map[string]agentConfig{"team": {BaseURL: "https://team.example"}})
	release, err := filelock.Acquire(m.path() + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wait := &configLockWait{Context: ctx, waiting: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- m.setEnabled(wait, "team", false, "") }()
	select {
	case <-wait.waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	opened := make(chan protocol.CommandMenu, 1)
	go func() { menu, _ := m.Menu(ctx, nil); opened <- menu }()
	select {
	case menu := <-opened:
		if menu.Items[0].Tag != "已启用" {
			t.Fatal("uncommitted switch became visible")
		}
	case <-ctx.Done():
		t.Fatal("waiting for a writer blocked the local menu")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("switch returned %v", err)
	}
	agents, err := loadConfig(t.Context(), m.path())
	if err != nil || !agents["team"].enabled() {
		t.Fatal("cancelled switch changed the configuration")
	}
}
