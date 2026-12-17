package a2a

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
	grpcv1 "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"google.golang.org/grpc"

	"nekocode/internal/testutil"
)

type grpcTestPeer struct {
	a2asrv.RequestHandler
	tenant string
}

func (p grpcTestPeer) SendMessage(_ context.Context, req *wire.SendMessageRequest) (wire.SendMessageResult, error) {
	if req.Tenant != p.tenant || len(req.Message.Parts) != 1 {
		return nil, fmt.Errorf("unexpected tenant or message")
	}
	if part := req.Message.Parts[0]; part.Text() != "hello" {
		if _, ok := part.Content.(wire.Data); !ok {
			return nil, fmt.Errorf("unexpected part")
		}
		return wire.NewMessage(wire.MessageRoleAgent, part), nil
	}
	return &wire.Task{ID: "job", ContextID: "conversation", Status: wire.TaskStatus{State: wire.TaskStateWorking}}, nil
}

func (p grpcTestPeer) GetTask(_ context.Context, req *wire.GetTaskRequest) (*wire.Task, error) {
	if req.Tenant != p.tenant || req.ID != "job" {
		return nil, fmt.Errorf("unexpected tenant or task ID")
	}
	return &wire.Task{ID: "job", ContextID: "conversation", Status: wire.TaskStatus{State: wire.TaskStateCompleted}}, nil
}

func TestGRPCDispatchAndResume(t *testing.T) {
	g := grpc.NewServer()
	peer := grpcTestPeer{}
	peer.tenant = "org/customer"
	grpcv1.NewHandler(peer).RegisterWith(g)
	defer g.Stop()
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			if r.Header.Get("Authorization") != "" {
				t.Error("discovery received credentials")
			}
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"url":"http://%s/grpc","protocolBinding":"GRPC","protocolVersion":"1.0","tenant":%q}]}`, r.Host, peer.tenant)
			return
		}
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-grpc-credential" || r.Header.Get("Grpc-Timeout") == "" {
			t.Error("missing credential or RPC deadline")
		}
		http.StripPrefix("/grpc", g).ServeHTTP(w, r)
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetHTTP1(true)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	defer server.Close()
	t.Setenv("A2A_GRPC_TEST_TOKEN", "test-grpc-credential")
	home := t.TempDir()
	session := func() string { return "current" }
	manager := New(home, session, nil)
	configure(t, manager, map[string]agentConfig{"peer": {CardURL: server.URL + "/card", TokenEnv: "A2A_GRPC_TEST_TOKEN"}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := manager.dispatch(ctx, "peer", sendInput{text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	resumed := New(home, session, nil)
	saved, err := resumed.task(ctx, "status", out.Ref)
	if err != nil || saved.Task == nil || saved.Task.Status.State != wire.TaskStateCompleted {
		t.Fatalf("status: %+v, %v", saved, err)
	}
	for _, raw := range []string{`[1,"a"]`, `false`, `0`, `""`, `null`} {
		out, err := (&TaskTool{Manager: resumed}).Execute(ctx, map[string]any{"action": "send", "agent": "peer", "data_json": raw})
		if err != nil || !strings.Contains(out.Text, `"data":`+raw) {
			t.Fatalf("gRPC data_json %s: %s %v", raw, out.Text, err)
		}
	}
	beforeRotation := calls.Load()
	conn, err := resumed.connect(ctx, "peer", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, conn.client.Destroy)
	t.Setenv("A2A_GRPC_TEST_TOKEN", "changed")
	_, err = conn.send(ctx, wire.NewMessage(wire.MessageRoleUser, wire.NewTextPart("hello")))
	if err == nil || !strings.Contains(err.Error(), "changed") || calls.Load() != beforeRotation {
		t.Fatalf("stale credentials reached server: calls=%d err=%v", calls.Load(), err)
	}
}

func TestGRPCEndpointRespectsCardOrigin(t *testing.T) {
	cardURL, err := url.Parse("https://peer.example/card")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		endpoint string
		accept   bool
	}{
		{"peer.example:443", true}, {"grpcs://peer.example/rpc", true},
		{"grpcs://other.example", false}, {"grpc://peer.example:443", false},
		{"unix:///run/peer.sock", false}, {"dns:///peer.example:443", false},
		{"https://peer.example/rpc?api_key=x", false},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			card := &wire.AgentCard{SupportedInterfaces: []*wire.AgentInterface{wire.NewAgentInterface(tc.endpoint, wire.TransportProtocolGRPC)}}
			_, err := selectEndpoint(card, cardURL, agentConfig{TokenEnv: "TOKEN", AllowHTTP: true})
			if (err == nil) != tc.accept {
				t.Fatalf("accepted=%t, err=%v", tc.accept, err)
			}
		})
	}
}
