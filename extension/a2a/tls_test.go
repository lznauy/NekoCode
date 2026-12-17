package a2a

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
	grpcv1 "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"google.golang.org/grpc"
)

func TestMutualTLSDispatch(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "A2A test issuer"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	pub, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	caFile := write("ca.pem", caPEM)
	issue := func(name string, id int64, usage x509.ExtKeyUsage) (string, string) {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(id), Subject: pkix.Name{CommonName: name}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
		der, err := x509.CreateCertificate(rand.Reader, c, ca, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		k, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return write(name+".crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), write(name+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
	}
	sf, sk := issue("server", 2, x509.ExtKeyUsageServerAuth)
	serverCert, err := tls.LoadX509KeyPair(sf, sk)
	if err != nil {
		t.Fatal(err)
	}
	df, dk := issue("discovery", 3, x509.ExtKeyUsageClientAuth)
	tf, tk := issue("task", 4, x509.ExtKeyUsageClientAuth)
	if _, err := (tlsFiles{CertFile: tf, KeyFile: dk}).load(t.Context(), dir); err == nil {
		t.Fatal("accepted mismatched key")
	}
	if _, err := (tlsFiles{CAFile: "missing.pem"}).load(t.Context(), dir); err == nil {
		t.Fatal("accepted missing CA file")
	}
	const version = "1.0"
	for _, binding := range []string{"HTTP+JSON", "JSONRPC", "GRPC"} {
		for _, private := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/private=%v", version, binding, private), func(t *testing.T) {
				g := grpc.NewServer()
				defer g.Stop()
				grpcv1.NewHandler(grpcTestPeer{}).RegisterWith(g)
				var dispatches atomic.Int32
				s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got := ""
					if len(r.TLS.PeerCertificates) > 0 {
						got = r.TLS.PeerCertificates[0].Subject.CommonName
					}
					if r.URL.Path == "/card" {
						want := ""
						if private {
							want = "discovery"
						}
						if got != want || r.Header.Get("Authorization") != "" {
							t.Errorf("discovery client identity = %q", got)
						}
						_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolVersion":"1.0","protocolBinding":%q,"url":"https://%s"}],"securitySchemes":{"cert":{"mtlsSecurityScheme":{}},"token":{"httpAuthSecurityScheme":{"scheme":"Bearer"}}},"securityRequirements":[{"schemes":{"cert":{},"token":{}}}]}`, binding, r.Host)
						return
					}
					dispatches.Add(1)
					wantHeader := ""
					wantHeader = "Bearer mtls-test-token"
					if got != "task" || r.Header.Get("Authorization") != wantHeader {
						t.Errorf("incorrect task identity %q", got)
					}
					if binding == "GRPC" {
						g.ServeHTTP(w, r)
						return
					}
					response := `{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"text":"ok"}]}}`
					if binding == "JSONRPC" {
						var rpc struct{ ID json.RawMessage }
						if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
							t.Error(err)
							return
						}
						_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, rpc.ID, response)
						return
					}
					_, _ = fmt.Fprint(w, response)
				}))
				s.EnableHTTP2 = true
				s.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientCAs: roots, ClientAuth: tls.VerifyClientCertIfGiven}
				if private {
					s.TLS.ClientAuth = tls.RequireAndVerifyClientCert
				}
				s.StartTLS()
				defer s.Close()
				t.Setenv("MTLS_TEST_TOKEN", "mtls-test-token")
				discovery := map[string]string{"ca_file": caFile}
				if private {
					discovery["cert_file"] = df
					discovery["key_file"] = dk
				}
				cfg := map[string]any{"card_url": s.URL + "/card", "card_auth": map[string]any{"tls": discovery}, "tls": map[string]string{"ca_file": caFile, "cert_file": tf, "key_file": tk}, "bearer_token_env": "MTLS_TEST_TOKEN"}
				raw, err := json.Marshal(map[string]any{"agents": map[string]any{"peer": cfg}})
				if err != nil {
					t.Fatal(err)
				}
				m := New(t.TempDir(), func() string { return "s" }, nil)
				if err = os.WriteFile(m.path(), raw, 0600); err != nil {
					t.Fatal(err)
				}
				if err = m.Reload(t.Context()); err != nil {
					t.Fatal(err)
				}
				reply, err := (&TaskTool{Manager: m}).Execute(t.Context(), map[string]any{"action": "send", "agent": "peer", "text": "hello"})
				if err != nil || (!strings.Contains(reply.Text, "ok") && !strings.Contains(reply.Text, "job")) {
					t.Fatalf("send = %s, %v", reply.Text, err)
				}
				if binding == "HTTP+JSON" && !private {
					for _, bad := range []map[string]string{
						{"ca_file": caFile},
						{"cert_file": tf, "key_file": tk},
					} {
						cfg["tls"] = bad
						raw, err := json.Marshal(map[string]any{"agents": map[string]any{"peer": cfg}})
						if err != nil {
							t.Fatal(err)
						}
						if err = os.WriteFile(m.path(), raw, 0600); err != nil {
							t.Fatal(err)
						}
						if err = m.Reload(t.Context()); err != nil {
							t.Fatal(err)
						}
						if _, err = m.dispatch(t.Context(), "peer", sendInput{text: "hello"}); err == nil || dispatches.Load() != 1 {
							t.Fatalf("unexpected dispatch: %v", err)
						}
					}
				}
			})
		}
	}
}

func TestTLSOutsideConfiguredScope(t *testing.T) {
	for _, fields := range []string{`"tls":{}`, `"tls":{"cert_file":"c.pem"}`, `"card_auth":{"tls":{"key_file":"k.pem"}}`, `"card_auth":{"tls":{"ca_file":"ca.pem"}}`} {
		_, err := parseConfig([]byte(fmt.Sprintf(`{"agents":{"peer":{"card_url":"http://127.0.0.1/card",%s}}}`, fields)))
		if err == nil {
			t.Errorf("accepted %s", fields)
		}
	}
	cardURL, _ := url.Parse("https://example.org/card")
	cfg := agentConfig{TLS: &tlsFiles{CertFile: "c.pem", KeyFile: "k.pem"}}
	for _, endpoint := range []string{"http://example.org/a2a", "https://other.example/a2a", "https://example.org:444/a2a"} {
		card := &wire.AgentCard{SupportedInterfaces: []*wire.AgentInterface{wire.NewAgentInterface(endpoint, wire.TransportProtocolJSONRPC)}}
		if _, err := selectEndpoint(card, cardURL, cfg); err == nil {
			t.Errorf("accepted %s", endpoint)
		}
	}
}
