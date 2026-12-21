package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"nekocode/agent/contextmgr"
	"nekocode/internal/attachment"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/tools/core"
)

func TestRoleHistoryStdioHelper(t *testing.T) {
	if os.Getenv("NEKOCODE_TEST_ROLE_HISTORY_STDIO") == "" {
		return
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "lookup", Version: "1"}, nil)
	srv.AddTool(&sdk.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, nil
	})
	if err := srv.Run(t.Context(), &sdk.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}

func TestRoleHistorySkipsUndeclaredSchemas(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "reader", "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read.\ntools: [builtin/read]\n")
	b, err := NewWithRole("reader")
	testutil.Check(t, err)
	defer testutil.Cleanup(t, b.Close)
	before := b.TaskRoleScope()
	probe := &catalogProbe{}
	b.toolbox.Registry.Register(probe)
	if got := b.TaskRoleScope(); got != before || probe.schemaReads.Load() != 0 {
		t.Fatalf("unrelated tool affected role history: before=%+v after=%+v schema reads=%d", before, got, probe.schemaReads.Load())
	}
}

func TestRoleResumeIgnoresYAMLFormattingAndDetectsInstructionChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	path := filepath.Join(".nekocode", "roles", "reader", "role.yaml")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"docs": map[string]any{
		"command": exe, "args": []string{"-test.run=^TestRoleHistoryStdioHelper$"},
		"env": map[string]string{"NEKOCODE_TEST_ROLE_HISTORY_STDIO": "1"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(filepath.Dir(path), ".mcp.json"), string(service))
	const dependency = "mcp: [{use: self/docs, tools: [lookup]}]\n"
	const manifest = dependency + "schema_version: 2\nid: reader\ninstructions: Read changes\ntools: [builtin/read]\n"
	approve := func() {
		t.Helper()
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		options := RoleMCPOptions{Entry: "main"}
		preview, err := RoleMCPAction(t.Context(), cwd, "reader", "self/docs", "mcp-approve", options)
		if err != nil {
			t.Fatal(err)
		}
		_, options.Fingerprint, _ = strings.Cut(strings.TrimSpace(preview), "Fingerprint: ")
		if _, err := RoleMCPAction(t.Context(), cwd, "reader", "self/docs", "mcp-approve", options); err != nil {
			t.Fatal(err)
		}
	}
	open := func() *Bot {
		t.Helper()
		approve()
		b, err := NewWithRole("reader")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	writeRoleFixture(t, path, manifest)
	a := open()
	id := a.EnsureSessionIdentity()
	if _, err := a.prepareRoleHistory(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	before := a.historyRole()
	revisions := filepath.Join(os.Getenv("HOME"), ".nekocode", "role-revisions")
	if _, err := os.Stat(revisions); !os.IsNotExist(err) {
		t.Fatalf("opening a new role created a revision registry: %v", err)
	}
	a.sessions.ctxMgr.Add("user", "What changed?", "user")
	const answer = "Updated the date in the draft."
	a.sessions.ctxMgr.Add("assistant", answer, "assistant")
	a.sessions.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "next", Content: "Check the date", Status: "pending"}})
	if err := a.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	formatted := dependency + "# Notes for maintainers\ntools:\n  - builtin/read\n\nid: reader\nschema_version: 2\ninstructions: Read changes\n"
	for _, tc := range []struct {
		data string
		same bool
	}{{formatted, true}, {strings.Replace(formatted, "Read changes", "Summarize changes", 1), false}} {
		writeRoleFixture(t, path, tc.data)
		b := open()
		// Resume reloads the process. The test binary uses a dynamic launch argument.
		approve()
		if err := b.ResumeSession(id); err != nil {
			t.Fatal(err)
		}
		_, mixed := b.sessions.ctxMgr.RoleState()
		todos := b.sessions.ctxMgr.Snapshot().Todos
		if (len(todos) == 1 && todos[0].ID == "next") != tc.same {
			t.Errorf("same role=%v, restored todos=%v", tc.same, todos)
		}
		keptAnswer := false
		for _, msg := range b.sessions.ctxMgr.BuildRequest(contextmgr.ModelRequest{}) {
			if msg.Role == "assistant" && msg.Content == answer {
				keptAnswer = true
			}
		}
		if (before == b.historyRole()) != tc.same || mixed == tc.same || keptAnswer != tc.same {
			t.Errorf("same role=%v, revision preserved=%v, mixed=%v, assistant answer preserved=%v",
				tc.same, before == b.historyRole(), mixed, keptAnswer)
		}
		if b.role.declared.Package.Digest == a.role.declared.Package.Digest || b.role.declared.Package.CheckManifest() != nil {
			t.Error("package verification did not use the newly loaded YAML bytes")
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReplacingSelectedRoleSkillKeepsUserMessage(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	dir := filepath.Join(".nekocode", "roles", "reader")
	writeRoleFixture(t, filepath.Join(dir, "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read documents.\nskills: [{use: self/review}]\n")
	skillPath := filepath.Join(dir, "skills", "review", "SKILL.md")
	const header = "---\nname: review\ndescription: Review documents\n---\n"
	writeRoleFixture(t, skillPath, header+"Original workflow.")
	b, err := NewWithRole("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	if err := b.SelectSkill("self/review"); err != nil {
		t.Fatal(err)
	}
	const request = "Please review the second draft."
	b.sessions.ctxMgr.AddUser(request, nil)
	writeRoleFixture(t, skillPath, header+"Revised workflow.")
	b.RefreshExtensions()
	if err := b.SelectSkill("self/review"); err != nil {
		t.Fatal(err)
	}
	var userFound, revisedFound bool
	for _, msg := range b.sessions.ctxMgr.BuildRequest(contextmgr.ModelRequest{}) {
		userFound = userFound || msg.Role == "user" && msg.Content == request
		revisedFound = revisedFound || strings.Contains(msg.Content, "Revised workflow.")
		if strings.Contains(msg.Content, "Original workflow.") {
			t.Fatal("replaced workflow still in the request")
		}
	}
	if !userFound || !revisedFound {
		t.Fatalf("after skill replacement, user request present = %v, revised workflow present = %v", userFound, revisedFound)
	}
}

func TestRoleResumeRequiresAttributedHistoryAndKeepsActiveSession(t *testing.T) {
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	seedPersistConfig(t)
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	for _, tc := range []struct {
		name    string
		role    types.RoleIdentity
		message types.Message
		want    string
	}{
		{"no context owner", types.RoleIdentity{}, types.Message{Role: "user", Source: "user", Content: "Continue"}, "context role identity"},
		{"incomplete context owner", types.RoleIdentity{ID: "reader"}, types.Message{Role: "user", Source: "user", Content: "Continue"}, "context role identity"},
		{"unattributed statement", b.historyRole(), types.Message{Role: "assistant", Content: "An answer"}, "message 1 (assistant)"},
		{"unattributed tool result", b.historyRole(), types.Message{Role: "tool", ToolCallID: "call", Content: "Output"}, "message 1 (tool)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := b.sessions.store.Current()
			snapshot.ContextRole = tc.role
			snapshot.Messages = []types.Message{tc.message}
			snapshot.Transcript = snapshot.Messages
			if err := b.sessions.store.Save(snapshot); err != nil {
				t.Fatal(err)
			}
			draft, err := b.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, ".nekocode", "sessions", snapshot.ID)
			read := func(name string) []byte {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			manifest, journal := read("session.json"), read("transcript.jsonl")
			if err := b.ResumeSession(snapshot.ID); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("resume error = %v, want %q", err, tc.want)
			}
			if b.CurrentSessionID() != draft.ID || !bytes.Equal(manifest, read("session.json")) || !bytes.Equal(journal, read("transcript.jsonl")) {
				t.Fatal("rejecting unattributed history changed the session or its saved files")
			}
		})
	}
	draft := b.sessions.store.Current()
	if _, err := b.activateSessionLocked(draft); err != nil {
		t.Fatalf("activate empty draft: %v", err)
	}
}

func TestRoleRoundTripKeepsEachRolesPlan(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	open := func(name string) *Bot {
		t.Helper()
		writeRoleFixture(t, filepath.Join(".nekocode", "roles", name, "role.yaml"), "schema_version: 2\nid: "+name+"\ninstructions: Help with planning.\ntools: [builtin/read]\n")
		b, err := NewWithRole(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testutil.Cleanup(t, b.Close) })
		return b
	}
	a, b := open("planner"), open("reader")
	savePlan := func(b *Bot, text string) {
		t.Helper()
		b.sessions.ctxMgr.Add("user", "Continue planning")
		b.sessions.ctxMgr.SelectTodoGroup("reading")
		b.sessions.ctxMgr.SetTodos([]protocol.TodoItem{{ID: "one", Content: text, Status: "pending"}})
		if err := b.saveSession(); err != nil {
			t.Fatal(err)
		}
	}
	savePlan(a, "Choose a book")
	id := a.CurrentSessionID()
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if snap := b.sessions.ctxMgr.Snapshot(); len(snap.Todos) != 0 || len(snap.TodoPlans) != 0 {
		t.Fatal("reader received planner's active plan")
	}
	savePlan(b, "Read chapter one")
	for _, tc := range []struct {
		bot  *Bot
		want string
	}{{a, "Choose a book"}, {b, "Read chapter one"}} {
		if err := tc.bot.ResumeSession(id); err != nil {
			t.Fatal(err)
		}
		snap := tc.bot.sessions.ctxMgr.Snapshot()
		items := snap.TodoPlans["reading"]
		if snap.TodoGroup != "reading" || len(snap.Todos) != 1 || len(items) != 1 || items[0].Content != tc.want {
			t.Fatalf("restored group %q, plan %+v", snap.TodoGroup, items)
		}
		tc.bot.sessions.ctxMgr.Add("user", "Continue")
		if err := tc.bot.saveSession(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDefaultRoleRebindRevokesOldArtifactAndAttachmentRoots(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	id := b.EnsureSessionIdentity()
	activate := func(full bool) {
		t.Helper()
		b.SetFullAccess(full)
		// Selecting a skill can change the active revision before a model
		// turn starts. It must also update the command's output access.
		if err := b.SelectSkill("hunt"); err != nil {
			t.Fatal(err)
		}
	}
	activate(true)
	b.sessions.ctxMgr.Add("user", "Track the work")
	old, err := b.sessions.output.store.PreserveOutput("first role revision")
	if err != nil {
		t.Fatal(err)
	}
	images, _ := attachment.ImageDir(id)
	oldImage := filepath.Join(images, "previous.png")
	activate(false)
	for _, path := range []string{old, oldImage} {
		if _, _, allowed, err := b.toolbox.Workspace().CheckRead(path); err != nil || allowed {
			t.Fatalf("old revision's root still active for %s: allowed=%v error=%v", path, allowed, err)
		}
	}
	own, err := b.sessions.output.store.PreserveOutput("second role revision")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(old) == filepath.Dir(own) {
		t.Fatal("role revisions share an output directory")
	}
	activate(true)
	if _, _, allowed, err := b.toolbox.Workspace().CheckRead(old); err != nil || !allowed {
		t.Fatalf("returning owner lost output: %v", err)
	}
	if _, _, allowed, err := b.toolbox.Workspace().CheckRead(own); err != nil || allowed {
		t.Fatal("returning owner can read other revision")
	}
}

func TestRoleSwitchKeepsReferenceScopeConsistent(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	id := b.CurrentSessionID()
	b.sessions.ctxMgr.Add("user", "retain history")
	done := make(chan error, 1)
	go func() {
		for i := range 6 {
			b.SetFullAccess(i%2 == 0)
			if err := b.SelectSkill("hunt"); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 256 {
		// Use the same critical section as a context_refs or handoff read.
		b.sessions.mu.RLock()
		actor, mixed := b.sessions.ctxMgr.RoleState()
		out := b.sessions.output
		b.sessions.mu.RUnlock()
		want, err := session.RoleOutputDir(id, actor.RoleIdentity)
		if err != nil || out.id != id || out.dir != want || out.mixed != mixed {
			t.Errorf("read the output of a different role revision: %v", err)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRoleCanReadOnlyTheImageAddedDuringItsTurn(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, stop := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"received\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	defer close(stop)
	cfg := config.Config{Active: "local/chat", Providers: []config.ProviderConfig{{Name: "local", Protocol: "openai", BaseURL: model.URL, Models: []config.ModelDefinition{{Name: "chat", Model: "test"}}}}, ImageUnderstandModels: []config.ImageUnderstandConfig{{Name: "reader", Model: "vision", Provider: "openai", Protocol: "openai", BaseURL: model.URL}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "reader", "role.yaml"), "schema_version: 2\nid: reader\ninstructions: Read images.\ntools: [builtin/image_understand]\n")
	b, err := NewWithRole("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	dir, err := attachment.ImageDir(b.EnsureSessionIdentity())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(dir, "original.png")
	selected, sibling := filepath.Join(dir, "selected.png"), filepath.Join(dir, "sibling.png")
	for _, path := range []string{original, selected, sibling} {
		if err = os.WriteFile(path, []byte("test artifact"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runCtx := protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: "read-images"})
	done := make(chan error, 1)
	go func() {
		input := protocol.InputWithImageAttachments("Review [Image #1]", []protocol.ImageAttachment{{Label: "[Image #1]", Path: original}}, false)
		_, err := b.Run(runCtx, input, []types.MessageImage{{Path: original}}, &subagentDemoHost{})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("run ended before steering: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, unavailable := range []string{filepath.Join(dir, "missing.png"), filepath.Join(t.TempDir(), "outside.png")} {
		batch := []protocol.ImageAttachment{{Label: "[Image #1]", Path: sibling}, {Label: "[Image #2]", Path: unavailable}}
		text := protocol.InputWithImageAttachments("Check [Image #1] and [Image #2]", batch, false)
		if err := b.SteerImages(runCtx, text, batch); err == nil {
			t.Fatal("accepted an incomplete image batch")
		}
		if _, _, allowed, err := b.toolbox.Workspace().CheckRead(sibling); err != nil || allowed {
			t.Fatalf("failed image batch granted access: allowed=%v err=%v", allowed, err)
		}
	}
	images := []protocol.ImageAttachment{{Label: "[Image #1]", Path: selected}}
	msg := protocol.InputWithImageAttachments("Check [Image #1]", images, false)
	if err = b.SteerImages(runCtx, msg, images); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{selected: true, sibling: false} {
		if _, _, allowed, err := b.toolbox.Workspace().CheckRead(path); err != nil || allowed != want {
			t.Fatalf("readability %s = %v, want %v: %v", path, allowed, want, err)
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = b.SteerImages(runCtx, msg, images); err == nil {
		t.Fatal("closed turn accepted an image")
	}

	// Text-only historical envelopes cannot prove who selected the file.
	b.sessions.ctxMgr.Add("user", protocol.InputWithImageAttachments("Example [Image #2]", []protocol.ImageAttachment{{Label: "[Image #2]", Path: sibling}}, false), "user")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	reopened, err := NewWithRole("reader")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reopened.Close)
	if err := reopened.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	checkRead := func(bot *Bot, path string, want bool) {
		t.Helper()
		if _, _, allowed, err := bot.toolbox.Workspace().CheckRead(path); err != nil || allowed != want {
			t.Fatalf("read %s = %v, want %v: %v", path, allowed, want, err)
		}
	}
	checkRead(reopened, original, true)
	checkRead(reopened, selected, true)
	checkRead(reopened, sibling, false)
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "other", "role.yaml"), "schema_version: 2\nid: other\ninstructions: Review.\ntools: [builtin/image_understand]\n")
	other, err := NewWithRole("other")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, other.Close)
	if err := other.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	checkRead(other, original, false)
	checkRead(other, selected, false)
	for _, msg := range other.sessions.ctxMgr.Snapshot().Messages {
		if strings.Contains(msg.Content, selected) || strings.Contains(msg.Content, original) || len(msg.Images) != 0 || len(msg.ToolImagePaths) != 0 {
			t.Fatal("other role received attachment references")
		}
	}
	other.sessions.ctxMgr.Add("user", "Continue the review", "user")
	if err := other.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := reopened.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	ordinaryFound := false
	for _, msg := range reopened.sessions.ctxMgr.BuildRequest(contextmgr.ModelRequest{}) {
		if strings.Contains(msg.Content, "Review [Image #1]") && strings.Contains(msg.Content, original) &&
			len(msg.Images) == 1 && msg.Images[0].Path == original {
			ordinaryFound = true
		}
	}
	if !ordinaryFound {
		t.Fatal("returning owner lost its ordinary image in the model request")
	}
	ownerSeesImage := false
	for _, msg := range reopened.sessions.ctxMgr.Snapshot().Messages {
		if strings.Contains(msg.Content, selected) && len(msg.ToolImagePaths) == 1 {
			ownerSeesImage = true
		}
	}
	if !ownerSeesImage {
		t.Fatal("returning owner cannot locate its image after a role handoff")
	}

	fork, err := reopened.ForkSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	forkDir, err := attachment.ImageDir(fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(forkDir, filepath.Base(selected))
	checkRead(reopened, copyPath, true)
	checkRead(reopened, selected, false)
	if err := reopened.DeleteSession(id); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(copyPath); err != nil || string(data) != "test artifact" {
		t.Fatalf("forked attachment: %q, %v", data, err)
	}
	found := false
	err = reopened.WalkSessionHistory(t.Context(), reopened.CurrentSessionID(), func(msg types.Message) error {
		if strings.Contains(msg.Content, selected) {
			return errors.New("fork still points to its parent's attachment")
		}
		if strings.Contains(msg.Content, copyPath) && len(msg.ToolImagePaths) == 1 && msg.ToolImagePaths[0] == copyPath && len(msg.Images) == 0 {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("fork is missing the independently owned tool-readable image")
	}
}

func TestSecondWindowPreservesActiveDraftImages(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	path, err := attachment.SaveImage(b.EnsureSessionIdentity(), []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10})
	if err != nil {
		t.Fatal(err)
	}
	other, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("draft image lost", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reopened.Close)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("abandoned draft was not cleaned", err)
	}
}

func TestSideQuestionUsesCurrentPermissionsBeforeNextTurn(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	requests := make(chan string, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests <- string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer model.Close()
	cfg := config.Default.Clone()
	cfg.Providers[0].BaseURL = model.URL
	cfg.Providers[0].APIKey = "fixture-local-side-question"
	testutil.Check(t, config.Save(cfg))
	b, err := New()
	testutil.Check(t, err)
	defer testutil.Cleanup(t, b.Close)
	b.EnsureSessionIdentity()
	b.SetFullAccess(true)
	_, err = b.prepareRoleHistory(t.Context(), "first")
	testutil.Check(t, err)
	cm := b.sessions.ctxMgr
	cm.Add("user", "public question", "user")
	cm.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "call", Function: types.FunctionCall{Name: "read"}}}})
	cm.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "read", Message: types.Message{ToolCallID: "call", Content: "private-result"}}})
	actor, _ := cm.RoleState()
	for _, full := range []bool{true, false, true} {
		b.SetFullAccess(full)
		ask, err := b.PrepareSideQuestion("status?")
		testutil.Check(t, err)
		_, err = ask(t.Context())
		testutil.Check(t, err)
		body := <-requests
		if !strings.Contains(body, "public question") || strings.Contains(body, "private-result") != full {
			t.Fatalf("incorrect side question evidence with full access %v", full)
		}
		if current, _ := cm.RoleState(); current != actor {
			t.Fatal("side question replaced foreground actor")
		}
	}
}

func TestTaskRoleScopeTracksIdlePermissionChange(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	b.sessions.ctxMgr.Add("user", "Review the draft", "user")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	original := b.TaskRoleScope()
	b.SetFullAccess(true)
	selected := b.TaskRoleScope()
	if selected.Role == original.Role || !selected.Mixed {
		t.Fatal("idle role scope still has its previous permissions")
	}
	if !selected.AllowsReport(original.Role) || selected.Allows(original.Role) || original.AllowsReport(selected.Role) {
		t.Fatal("raising approval mode should grant only the earlier published report")
	}
	for _, other := range []protocol.RoleIdentity{{ID: "other", Revision: original.Role.Revision}, {ID: original.Role.ID, Revision: "changed-tools"}} {
		if selected.AllowsReport(other) {
			t.Fatalf("unrelated role revision can deliver a report: %+v", other)
		}
	}
	got, err := b.prepareRoleHistory(t.Context(), "next")
	if err != nil {
		t.Fatal(err)
	}
	if got != selected || b.TaskRoleScope() != got {
		t.Fatalf("selected scope %+v, model scope %+v", selected, got)
	}
}

func TestToolContractIgnoresProseDescriptionChanges(t *testing.T) {
	a := toolContract(core.Descriptor{
		Name:        "todo_update",
		Description: "Old description wording.",
		Parameters: []core.Parameter{{
			Name:        "status",
			Type:        "string",
			Description: "Old parameter wording.",
			Enum:        []string{"pending", "completed"},
			Required:    true,
		}},
	})
	b := toolContract(core.Descriptor{
		Name:        "todo_update",
		Description: "Completely rewritten description wording.",
		Parameters: []core.Parameter{{
			Name:        "status",
			Type:        "string",
			Description: "New parameter wording.",
			Enum:        []string{"pending", "completed"},
			Required:    true,
		}},
	})
	c := toolContract(core.Descriptor{
		Name:        "todo_update",
		Description: "Old description wording.",
		Parameters: []core.Parameter{{
			Name:        "status",
			Type:        "string",
			Description: "Old parameter wording.",
			Enum:        []string{"pending", "completed", "blocked"},
			Required:    true,
		}},
	})
	ea, _ := json.Marshal(a)
	eb, _ := json.Marshal(b)
	ec, _ := json.Marshal(c)
	if string(ea) != string(eb) {
		t.Fatalf("prose wording changed contract:\n%s\n%s", ea, eb)
	}
	if string(ea) == string(ec) {
		t.Fatalf("enum capability change did not change contract: %s", ea)
	}
}
