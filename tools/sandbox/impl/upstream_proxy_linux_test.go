//go:build linux

package impl

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRestrictedNativeUpstreamProxyEndToEnd(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("requires Linux native namespaces")
	}

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "native-upstream-ok")
	}))
	defer target.Close()

	corpHTTP, seenHTTP, muHTTP := startFakeUpstreamHTTPProxy(t, false, "corp", "pw123", target.Listener.Addr().String())
	httpProxyURL := strings.Replace(corpHTTP.URL, "http://", "http://corp:pw123@", 1)

	profile := Profile{
		Workspace:       t.TempDir(),
		OutboundDomains: []string{"*.example.com"},
		DeniedDomains:   []string{"secret.example.com"},
		UpstreamProxy:   httpProxyURL,
	}

	out, err := Run(t.Context(), "curl -fsS --max-time 5 http://api.example.com/", profile, 10*time.Second)
	if err != nil || !strings.Contains(out, "native-upstream-ok") {
		t.Fatalf("Linux native upstream HTTP proxy failed: %v\n%s", err, out)
	}

	_, err = Run(t.Context(), "curl -fsS --max-time 5 http://secret.example.com/", profile, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "domain denied by secret.example.com") {
		t.Fatalf("expected denied_domains block before upstream proxy, got: %v", err)
	}
	muHTTP.Lock()
	for _, entry := range *seenHTTP {
		if strings.Contains(entry, "secret.example.com") {
			t.Fatalf("denied domain reached upstream proxy: %v", *seenHTTP)
		}
	}
	muHTTP.Unlock()

	// Also verify upstream SOCKS5 chaining from inside Linux native namespaces.
	socksAddr, _, _ := startFakeUpstreamSOCKS5Proxy(t, "", "", target.Listener.Addr().String())
	socksProfile := Profile{
		Workspace:       t.TempDir(),
		OutboundDomains: []string{"*.example.com"},
		UpstreamProxy:   "socks5h://" + socksAddr,
	}
	out, err = Run(t.Context(), "curl -fsS --max-time 5 http://api.example.com/", socksProfile, 10*time.Second)
	if err != nil || !strings.Contains(out, "native-upstream-ok") {
		t.Fatalf("Linux native upstream SOCKS5 proxy failed: %v\n%s", err, out)
	}
}
