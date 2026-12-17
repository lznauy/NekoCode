package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
	grpcv1 "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"google.golang.org/grpc"

	"nekocode/protocol"
)

type authorizationPeer struct {
	a2asrv.RequestHandler
	prompt   *wire.Message
	decision string
	state    atomic.Bool
	sends    atomic.Int32
}

func (p *authorizationPeer) task() *wire.Task {
	t := &wire.Task{ID: "t", ContextID: "c", Status: wire.TaskStatus{State: wire.TaskStateAuthRequired, Message: p.prompt}}
	if p.state.Load() {
		t.Status = wire.TaskStatus{State: wire.TaskStateCompleted}
		t.History = []*wire.Message{wire.NewMessage(wire.MessageRoleAgent, wire.NewTextPart("final answer from history"))}
	}
	return t
}

func (p *authorizationPeer) SendMessage(_ context.Context, req *wire.SendMessageRequest) (wire.SendMessageResult, error) {
	if req.Config == nil || req.Config.HistoryLength == nil || *req.Config.HistoryLength != 1 {
		return nil, fmt.Errorf("expected one history entry on send")
	}
	if p.sends.Add(1) > 1 {
		if req.Message.TaskID != "t" || req.Message.ContextID != "c" || len(req.Message.Parts) != 1 || req.Message.Parts[0].Text() != p.decision {
			return nil, fmt.Errorf("unexpected authorization response")
		}
		p.state.Store(true)
	}
	return p.task(), nil
}
func (p *authorizationPeer) GetTask(_ context.Context, req *wire.GetTaskRequest) (*wire.Task, error) {
	if req.ID != "t" || req.HistoryLength == nil || *req.HistoryLength != 1 {
		return nil, fmt.Errorf("unexpected task or requested history")
	}
	return p.task(), nil
}

func TestOutOfBandAuthorizationAndHistory(t *testing.T) {
	const version = "1.0"
	for _, binding := range []string{"HTTP+JSON", "JSONRPC", "GRPC"} {
		t.Run(version+"/"+binding, func(t *testing.T) {
			const finish = "I have completed the requested authorization out of band."
			peer := &authorizationPeer{prompt: wire.NewMessage(wire.MessageRoleAgent, wire.NewDataPart(map[string]any{"url": "https://example.org/consent"})), decision: finish}
			var rpc http.Handler
			switch binding {
			case "GRPC":
				g := grpc.NewServer()
				defer g.Stop()
				grpcv1.NewHandler(peer).RegisterWith(g)
				rpc = g
			case "HTTP+JSON":
				rpc = a2asrv.NewRESTHandler(peer)
			case "JSONRPC":
				rpc = a2asrv.NewJSONRPCHandler(peer)
			}
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/card" {
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":%q,"protocolVersion":%q,"url":"http://%s"}]}`, binding, version, r.Host)
					return
				}
				rpc.ServeHTTP(w, r)
			}))
			s.Config.Protocols = new(http.Protocols)
			s.Config.Protocols.SetHTTP1(true)
			s.Config.Protocols.SetUnencryptedHTTP2(true)
			s.Start()
			defer s.Close()
			for _, flow := range []string{"confirm", "decline", "automatic", "dismiss"} {
				t.Run(flow, func(t *testing.T) {
					peer.sends.Store(0)
					peer.state.Store(false)
					peer.decision = finish
					if flow == "decline" {
						peer.decision = "I decline the requested authorization."
					}
					m := New(t.TempDir(), func() string { return "s" }, func(req protocol.QuestionRequest) protocol.QuestionReply {
						if len(req.Questions) != 1 || req.Questions[0].Custom || !strings.Contains(req.Questions[0].Question, "https://example.org/consent") {
							t.Fatalf("invalid authorization prompt: %+v", req.Questions)
						}
						if flow == "automatic" {
							peer.state.Store(true)
						}
						if flow == "dismiss" {
							return protocol.QuestionReply{Rejected: true}
						}
						answer := "已在外部完成授权"
						if flow == "decline" {
							answer = "拒绝授权"
						}
						return protocol.QuestionReply{Answers: [][]string{{answer}}}
					})
					configure(t, m, map[string]agentConfig{"peer": {CardURL: s.URL + "/card"}})
					tool := TaskTool{Manager: m}
					start, err := tool.Execute(t.Context(), map[string]any{"agent": "peer", "action": "send", "text": "start"})
					if err != nil {
						t.Fatal(err)
					}
					var opened result
					if err = json.Unmarshal([]byte(start.Text), &opened); err != nil || opened.Ref == "" || opened.Task == nil || opened.Task.Status.State != wire.TaskStateAuthRequired {
						t.Fatalf("start: %s, %v", start.Text, err)
					}
					reply, err := tool.Execute(t.Context(), map[string]any{"ref": opened.Ref, "action": "reply"})
					if flow == "dismiss" {
						if err == nil || peer.sends.Load() != 1 {
							t.Fatalf("dismiss: %v sends=%d", err, peer.sends.Load())
						}
						return
					}
					wantSends := int32(2)
					if flow == "automatic" {
						wantSends = 1
					}
					if err != nil || peer.sends.Load() != wantSends || !strings.Contains(reply.Text, "final answer from history") {
						t.Fatalf("reply: %s %v sends=%d", reply.Text, err, peer.sends.Load())
					}
					restored := New(m.home, m.session, nil).Command(t.Context(), []string{"status", opened.Ref})
					if !strings.Contains(restored, "本地") || !strings.Contains(restored, "final answer from history") {
						t.Fatalf("restored status: %s", restored)
					}
				})
			}
		})
	}
}

func TestAuthorizationWithoutStatusMessage(t *testing.T) {
	var changed atomic.Bool
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
			return
		}
		stamp := "2026-01-01T01:00:00Z"
		if changed.Load() {
			stamp = "2026-01-01T02:00:00Z"
		}
		task := fmt.Sprintf(`{"id":"t","contextId":"c","status":{"state":"TASK_STATE_AUTH_REQUIRED","timestamp":%q},"history":[{"messageId":"previous","role":"ROLE_AGENT","parts":[{"text":"previous question"}]}]}`, stamp)
		if r.Method == http.MethodPost {
			sends.Add(1)
			_, _ = fmt.Fprintf(w, `{"task":%s}`, task)
			return
		}
		_, _ = fmt.Fprint(w, task)
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, func(req protocol.QuestionRequest) protocol.QuestionReply {
		if len(req.Questions) != 1 || req.Questions[0].Custom || strings.Contains(req.Questions[0].Question, "previous question") {
			t.Fatalf("unrelated history displayed: %+v", req.Questions)
		}
		changed.Store(true)
		return protocol.QuestionReply{Answers: [][]string{{"已在外部完成授权"}}}
	})
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	task, err := m.dispatch(t.Context(), "peer", sendInput{text: "start"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.task(t.Context(), "reply", task.Ref)
	if err == nil || !strings.Contains(err.Error(), "changed") || sends.Load() != 1 {
		t.Fatalf("stale authorization sent: err=%v sends=%d", err, sends.Load())
	}
}
