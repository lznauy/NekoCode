package integration_test

import (
	"context"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/runtime"
)

func TestSessionPagesRequirePagingServices(t *testing.T) {

	r := runtime.New(runtime.RunnerFunc(func(context.Context, string, runtime.RunHost) (string, error) {
		t.Error("unexpected run")
		return "", nil
	}), runtime.ServiceGroups{Sessions: runtime.SessionsServices{
		CurrentSessionID: func() string { return "session" }, ListSessions: func() []runtime.SessionMeta { return nil }, SessionMessages: func() []runtime.DisplayMessage { t.Fatal("full history read during paging"); return nil },
	}})
	defer testutil.Cleanup(t, r.Close)
	if _, err := r.SessionMessagesPage(1, 1); err == nil {
		t.Fatal("missing page service accepted")
	}
	if _, err := r.SessionHistoryWindow(0, 1); err == nil {
		t.Fatal("missing window service accepted")
	}
	for _, args := range [][2]int{{-1, 1}, {4, 1}, {0, 0}, {0, 1001}} {
		if _, err := r.SessionMessagesPage(args[0], args[1]); err == nil {
			t.Fatalf("invalid page accepted: %v", args)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SessionMessagesPage(0, 1); err == nil {
		t.Fatal("closed runtime returned a page")
	}
}
