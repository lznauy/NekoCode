package integration_test

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime"
	"nekocode/runtime/internal/core"
)

type deliveryRouteConnector struct {
	name  string
	calls atomic.Int32
}

func (c *deliveryRouteConnector) Name() string                { return c.name }
func (c *deliveryRouteConnector) Start(context.Context) error { return nil }
func (c *deliveryRouteConnector) Stop() error                 { return nil }
func (c *deliveryRouteConnector) HandleCommand(context.Context, []string) (string, error) {
	return "", nil
}
func (c *deliveryRouteConnector) DeliverFile(context.Context, string) error {
	c.calls.Add(1)
	return nil
}

func TestDeliveryRoutesFromActualRunContext(t *testing.T) {
	type result struct {
		source runtime.SourceRef
		sent   []string
		err    error
	}
	results := make(chan result, 1)
	var rt *runtime.Runtime
	rt = runtime.New(runtime.RunnerFunc(func(ctx context.Context, target string, _ runtime.RunHost) (string, error) {
		if target == "default" {
			target = ""
		}
		// Match Agent.getCtx: lifecycle cancellation + execution identity,
		// without arbitrary values from the runner's incoming context.
		toolCtx := protocol.WithExecutionIdentity(context.Background(), protocol.ExecutionFromContext(ctx))
		sent, err := rt.DeliverConnectorFile(toolCtx, target, "/local/snapshot.zip")
		results <- result{core.RunSourceFromContext(ctx), sent, err}
		return "done", nil
	}), runtime.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	tg, fs := &deliveryRouteConnector{name: "telegram"}, &deliveryRouteConnector{name: "feishu"}
	for _, conn := range []*deliveryRouteConnector{tg, fs} {
		rt.RegisterConnector(conn.name, func(host runtime.ConnectorRuntime) runtime.Connector {
			if host != rt {
				t.Fatalf("connector received %T, want the shared application runtime", host)
			}
			return conn
		})
		if _, err := rt.Connect(t.Context(), conn.name, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		source runtime.SourceRef
		target string
		want   []string
	}{
		{"reply to telegram only", runtime.SourceRef{Kind: "telegram", ID: "123"}, "default", []string{"telegram"}},
		{"reply to feishu only", runtime.SourceRef{Kind: "feishu", ID: "chat"}, "default", []string{"feishu"}},
		{"local needs target", runtime.SourceRef{Kind: "tui"}, "default", nil},
		{"no source needs target", runtime.SourceRef{}, "default", nil},
		{"source cannot request broadcast", runtime.SourceRef{Kind: "*"}, "default", nil},
		{"explicit target", runtime.SourceRef{Kind: "tui"}, "feishu", []string{"feishu"}},
		{"explicit broadcast", runtime.SourceRef{Kind: "tui"}, "*", []string{"feishu", "telegram"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeTG, beforeFS := tg.calls.Load(), fs.calls.Load()
			caller := core.WithRunSource(t.Context(), runtime.SourceRef{Kind: "wrong-caller-source"})
			id, err := rt.StartRun(caller, runtime.Input{Source: tc.source, Text: tc.target})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := rt.WaitRun(ctx, id); err != nil {
				t.Fatal(err)
			}
			got := <-results
			if got.source != tc.source || !reflect.DeepEqual(got.sent, tc.want) || (got.err != nil) != (tc.want == nil) {
				t.Fatalf("route=%+v want=%v", got, tc.want)
			}
			if tc.want == nil && (tg.calls.Load() != beforeTG || fs.calls.Load() != beforeFS) {
				t.Fatal("ambiguous default sent a file")
			}
		})
	}
}
