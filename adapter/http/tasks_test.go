package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	controlruntime "nekocode/runtime"
)

func TestTaskManagementHTTPRoutes(t *testing.T) {
	var deleted, exported bool
	services := controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
		CurrentSessionID: func() string { return "parent" }, ListSessions: func() []controlruntime.SessionMeta { return []controlruntime.SessionMeta{{ID: "parent"}} }, SessionMessages: func() []controlruntime.DisplayMessage { return nil },
		Subagents: func(parent string) ([]controlruntime.SubagentSummary, error) {
			return []controlruntime.SubagentSummary{{ID: "child", SessionID: parent, Status: "completed"}}, nil
		},
		SubagentToolOutput: func(parent, id string, seq int, offset int64) (controlruntime.SubagentOutputPage, error) {
			if seq != 3 || offset != 4294967307 {
				return controlruntime.SubagentOutputPage{}, fmt.Errorf("wrong sequence %d or byte offset %d", seq, offset)
			}
			return controlruntime.SubagentOutputPage{}, nil
		},
		DeleteSubagent: func(parent, id string) error {
			if parent != "parent" || id != "child" {
				return fmt.Errorf("wrong identity")
			}
			deleted = true
			return nil
		},
		SearchSubagentOutputs: func(_ context.Context, parent, id, query string, after, limit int) (controlruntime.TaskSearchPage, error) {
			if parent != "parent" || id != "child" || query != "needle" || after != 2 || limit != 3 {
				return controlruntime.TaskSearchPage{}, fmt.Errorf("wrong query")
			}
			return controlruntime.TaskSearchPage{Hits: []controlruntime.TaskSearchHit{{Sequence: 3, Preview: "needle"}}}, nil
		},
		ExportSubagentOutputs: func(_ context.Context, parent, id string, w io.Writer) error {
			if parent != "parent" || id != "child" {
				return fmt.Errorf("wrong task")
			}
			exported = true
			_, err := io.WriteString(w, "full report")
			return err
		},
	}}
	rt := controlruntime.New(controlruntime.RunnerFunc(func(context.Context, string, controlruntime.RunHost) (string, error) { return "", nil }), services)
	defer testutil.Cleanup(t, rt.Close)
	handler := New(rt).Handler()
	request := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	if rec := request("GET", "/tasks?attention_only=true"); rec.Code != 200 || strings.Contains(rec.Body.String(), "child") {
		t.Fatal(rec.Body.String())
	}
	if rec := request("GET", "/tasks?attention_only=maybe"); rec.Code != 400 {
		t.Fatal(rec.Code)
	}
	for _, path := range []string{"/tasks?all=1&limit=1", "/tasks/child/output?session_id=parent&sequence=3&offset=4294967307", "/tasks/child/search?session_id=parent&query=needle&after=2&limit=3", "/background?session_id=parent", "/demands?session_id=parent"} {
		rec := request("GET", path)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/tasks", "/background", "/demands"} {
		if rec := request("HEAD", path); rec.Code != 200 {
			t.Errorf("HEAD %s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	rec := request("GET", "/tasks/child/export?session_id=parent")
	if rec.Code != 200 || rec.Body.String() != "full report" || !exported {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	rec = request("GET", "/tasks/other/export?session_id=parent")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "wrong task") {
		t.Fatalf("invalid export reported success: %d %s", rec.Code, rec.Body.String())
	}
	if rec = request("DELETE", "/tasks/child"); rec.Code != 400 || deleted {
		t.Fatal("delete without session identity accepted")
	}
	if rec = request("DELETE", "/tasks/child?session_id=parent"); rec.Code != 200 || !deleted {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
}

type listOnlyRuntime struct{ Runtime }

func (listOnlyRuntime) CurrentSessionID() string { return "selected" }
func (listOnlyRuntime) Subagents(f controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	return controlruntime.SubagentPage{SessionID: f.SessionID}, nil
}
func TestTaskListWithoutMutationCapabilities(t *testing.T) {
	handler := New(listOnlyRuntime{}).Handler()
	for _, tc := range []struct {
		method, path string
		code         int
		session      string
	}{
		{"GET", "/tasks", 200, "selected"}, {"GET", "/tasks?session_id=explicit", 200, "explicit"},
		{"DELETE", "/tasks/child?session_id=selected", 501, ""},
		{"GET", "/background", 501, ""},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.session) {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

type partialTaskRuntime struct{ Runtime }

func (partialTaskRuntime) CurrentSessionID() string { return "selected" }
func (partialTaskRuntime) BackgroundDemands(parent string) ([]controlruntime.BackgroundDemand, error) {
	return []controlruntime.BackgroundDemand{{SessionID: parent}}, nil
}
func (partialTaskRuntime) SubagentToolOutput(parent, id string, seq int, offset int64) (controlruntime.SubagentOutputPage, error) {
	if parent != "parent" || id != "child" || seq != 2 || offset != 4 {
		return controlruntime.SubagentOutputPage{}, fmt.Errorf("bad request")
	}
	return controlruntime.SubagentOutputPage{}, nil
}
func (partialTaskRuntime) CancelBackgroundTask(_ context.Context, parent, id string) error {
	if parent != "parent" || id != "child" {
		return fmt.Errorf("bad cancel")
	}
	return nil
}

func TestIndependentTaskCapabilities(t *testing.T) {
	h := New(partialTaskRuntime{}).Handler()
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/demands", 200}, {"GET", "/background", 501},
		{"GET", "/tasks/child/output?session_id=parent&sequence=2&offset=4", 200},
		{"GET", "/tasks/child/history?session_id=parent", 501},
		{"POST", "/background/child/cancel", 400},
		{"POST", "/background/child/cancel?session_id=parent", 200},
		{"POST", "/background/stop?session_id=parent", 501},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.code || tc.path == "/demands" && !strings.Contains(rec.Body.String(), "selected") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
