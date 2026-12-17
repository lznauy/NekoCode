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
)

type extendedTestPeer struct {
	grpcTestPeer
	card *wire.AgentCard
}

func (p extendedTestPeer) GetExtendedAgentCard(context.Context, *wire.GetExtendedAgentCardRequest) (*wire.AgentCard, error) {
	return p.card, nil
}

func TestExtendedCardCatalogAndDispatch(t *testing.T) {
	const version = "1.0"
	for _, transport := range []wire.TransportProtocol{"HTTP+JSON", "JSONRPC", "GRPC"} {
		t.Run(string(version)+"/"+string(transport), func(t *testing.T) {
			const token = "fake&extended-card-token"
			t.Setenv("EXTENDED_TEST_TOKEN", token)
			peer := extendedTestPeer{card: &wire.AgentCard{
				Name: "Member", Description: "Member catalog", Version: "1", DefaultInputModes: []string{"application/json"}, DefaultOutputModes: []string{"application/json"},
				Skills: []wire.AgentSkill{{ID: "lookup", Name: "Lookup", Description: token, Tags: []string{"search"}, Examples: []string{"find item"}}},
			}}
			var handler http.Handler
			switch transport {
			case "GRPC":
				g := grpc.NewServer()
				defer g.Stop()
				grpcv1.NewHandler(peer).RegisterWith(g)
				handler = g
			case "JSONRPC":
				handler = a2asrv.NewJSONRPCHandler(peer)
			case "HTTP+JSON":
				handler = a2asrv.NewRESTHandler(peer)
			}
			var cards, bootstrap, tasks atomic.Int32
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/discovery" {
					cards.Add(1)
					if r.Header.Get("Authorization") != "" {
						t.Error("discovery received task identity")
					}
					_, _ = fmt.Fprint(w, `{"defaultInputModes":["text/plain"],"skills":[{"id":"public","examples":["say hello"]}],`)
					_, _ = fmt.Fprintf(w, `"supportedInterfaces":[{"url":"http://%s/boot","protocolVersion":"1.0","protocolBinding":%q}],"capabilities":{"extendedAgentCard":true}}`, r.Host, transport)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("incorrect extended card or task credential")
				}
				switch {
				case strings.HasPrefix(r.URL.Path, "/boot"):
					bootstrap.Add(1)
					http.StripPrefix("/boot", handler).ServeHTTP(w, r)
				case strings.HasPrefix(r.URL.Path, "/member"):
					tasks.Add(1)
					http.StripPrefix("/member", handler).ServeHTTP(w, r)
				default:
					http.NotFound(w, r)
				}
			}))
			s.Config.Protocols = new(http.Protocols)
			s.Config.Protocols.SetHTTP1(true)
			s.Config.Protocols.SetUnencryptedHTTP2(true)
			s.Start()
			defer s.Close()
			peer.card.SupportedInterfaces = []*wire.AgentInterface{{URL: s.URL + "/member", ProtocolBinding: transport, ProtocolVersion: version}}
			m := New(t.TempDir(), func() string { return "session" }, nil)
			cfg := agentConfig{CardURL: s.URL + "/discovery"}
			configure(t, m, map[string]agentConfig{"peer": cfg})
			catalog := CatalogTool{Manager: m}
			if _, err := catalog.Execute(t.Context(), nil); err != nil || cards.Load() != 0 {
				t.Fatalf("inventory contacted peer: %v", err)
			}
			args := map[string]any{"agent": "peer"}
			out, err := catalog.Execute(t.Context(), args)
			if err != nil || !strings.Contains(out.Text, `"source":"discovery"`) || !strings.Contains(out.Text, "say hello") || !strings.Contains(out.Text, "credential") || bootstrap.Load() != 0 {
				t.Fatalf("public: %s %v", out.Text, err)
			}
			cfg.TokenEnv = "EXTENDED_TEST_TOKEN"
			configure(t, m, map[string]agentConfig{"peer": cfg})
			out, err = catalog.Execute(t.Context(), args)
			if err != nil || !json.Valid([]byte(out.Text)) || !strings.Contains(out.Text, `"source":"extended"`) || !strings.Contains(out.Text, "find item") || !strings.Contains(out.Text, "[REDACTED_CREDENTIAL]") || tasks.Load() != 0 {
				t.Fatalf("extended: %s %v", out.Text, err)
			}
			out, err = (&TaskTool{Manager: m}).Execute(t.Context(), map[string]any{"agent": "peer", "action": "send", "data": map[string]any{"lookup": "item"}})
			if err != nil || !strings.Contains(out.Text, "lookup") || bootstrap.Load() != 2 || tasks.Load() != 1 {
				t.Fatalf("dispatch: %s %v (boot=%d task=%d)", out.Text, err, bootstrap.Load(), tasks.Load())
			}
		})
	}
}
