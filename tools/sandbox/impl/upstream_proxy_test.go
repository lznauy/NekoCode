package impl

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// startFakeUpstreamHTTPProxy starts a mock corporate HTTP (or HTTPS) proxy that
// verifies optional Basic auth and routes allowed requests (both plain HTTP and
// CONNECT tunnels) to targetServer instead of the real internet.
func startFakeUpstreamHTTPProxy(t *testing.T, useTLS bool, wantUser, wantPass string, targetAddr string) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var seen []string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if wantUser != "" || wantPass != "" {
			want := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))
			if r.Header.Get("Proxy-Authorization") != want {
				w.Header().Set("Proxy-Authenticate", `Basic realm="corp"`)
				http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
				return
			}
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.Host)
		mu.Unlock()

		if r.Method == http.MethodConnect {
			up, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				_ = up.Close()
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			client, buf, err := hj.Hijack()
			if err != nil {
				_ = up.Close()
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
			_ = buf.Flush()
			go func() {
				_, _ = io.Copy(up, buf)
				closeWrite(up)
			}()
			go func() {
				_, _ = io.Copy(client, up)
				closeWrite(client)
				_ = up.Close()
				_ = client.Close()
			}()
			return
		}

		// Plain HTTP forward to targetAddr.
		outReq := r.Clone(r.Context())
		outReq.RequestURI = ""
		outReq.URL.Scheme = "http"
		outReq.URL.Host = targetAddr
		outReq.Header.Del("Proxy-Authorization")
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})

	var srv *httptest.Server
	if useTLS {
		srv = httptest.NewTLSServer(handler)
	} else {
		srv = httptest.NewServer(handler)
	}
	t.Cleanup(srv.Close)
	return srv, &seen, &mu
}

// startFakeUpstreamSOCKS5Proxy starts a mock corporate SOCKS5 proxy supporting
// no-auth or RFC 1929 username/password auth, forwarding domain CONNECTs to targetAddr.
func startFakeUpstreamSOCKS5Proxy(t *testing.T, wantUser, wantPass, targetAddr string) (string, *[]string, *sync.Mutex) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	var seen []string

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				var hdr [2]byte
				if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(conn, methods); err != nil {
					return
				}
				if wantUser != "" || wantPass != "" {
					_, _ = conn.Write([]byte{0x05, 0x02})
					var authVer [2]byte
					if _, err := io.ReadFull(conn, authVer[:]); err != nil || authVer[0] != 0x01 {
						return
					}
					u := make([]byte, authVer[1])
					if _, err := io.ReadFull(conn, u); err != nil {
						return
					}
					var plen [1]byte
					if _, err := io.ReadFull(conn, plen[:]); err != nil {
						return
					}
					p := make([]byte, plen[0])
					if _, err := io.ReadFull(conn, p); err != nil {
						return
					}
					if string(u) != wantUser || string(p) != wantPass {
						_, _ = conn.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = conn.Write([]byte{0x01, 0x00})
				} else {
					_, _ = conn.Write([]byte{0x05, 0x00})
				}

				var reqHdr [4]byte
				if _, err := io.ReadFull(conn, reqHdr[:]); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 || reqHdr[3] != 0x03 {
					_, _ = conn.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				var dlen [1]byte
				if _, err := io.ReadFull(conn, dlen[:]); err != nil {
					return
				}
				domain := make([]byte, dlen[0])
				if _, err := io.ReadFull(conn, domain); err != nil {
					return
				}
				var portBuf [2]byte
				if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(portBuf[:])

				mu.Lock()
				seen = append(seen, fmt.Sprintf("%s:%d", string(domain), port))
				mu.Unlock()

				up, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				_ = conn.SetDeadline(time.Time{})
				done := make(chan struct{})
				go func() {
					_, _ = io.Copy(up, conn)
					closeWrite(up)
					close(done)
				}()
				_, _ = io.Copy(conn, up)
				closeWrite(conn)
				<-done
			}(c)
		}
	}()

	return ln.Addr().String(), &seen, &mu
}

func TestEgressProxyChainsThroughUpstreamHTTPProxyWithAuth(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "via-corp-http:"+r.Host)
	}))
	defer httpTarget.Close()

	httpsTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "via-corp-https:"+r.Host)
	}))
	defer httpsTarget.Close()

	// Route plain HTTP to httpTarget and CONNECT to httpsTarget via one mock proxy.
	// Use httpTarget for plain HTTP test first, then httpsTarget for CONNECT test.
	corpHTTP, seenHTTP, muHTTP := startFakeUpstreamHTTPProxy(t, false, "alice", "s3cr3t", httpTarget.Listener.Addr().String())
	u, _ := url.Parse(corpHTTP.URL)
	u.User = url.UserPassword("alice", "s3cr3t")

	proxy, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, []string{"secret.example.com"}, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	proxyURL, _ := url.Parse("http://" + proxy.addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	// Allowed plain HTTP goes through corporate proxy with Basic auth.
	resp, err := client.Get("http://api.example.com/hello")
	if err != nil {
		t.Fatalf("plain HTTP via upstream proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "via-corp-http:") {
		t.Fatalf("unexpected plain HTTP response: %d %q", resp.StatusCode, string(body))
	}

	// Denied domain must be blocked BEFORE reaching corporate proxy.
	resp, err = client.Get("http://secret.example.com/nope")
	if err != nil {
		t.Fatalf("denied HTTP request error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for denied domain, got %d", resp.StatusCode)
	}
	muHTTP.Lock()
	for _, s := range *seenHTTP {
		if strings.Contains(s, "secret.example.com") {
			t.Fatalf("denied domain leaked to upstream proxy: %v", *seenHTTP)
		}
	}
	muHTTP.Unlock()

	// HTTPS CONNECT through corporate proxy (including HTTPS-to-upstream-proxy TLS).
	corpTLS, seenTLS, muTLS := startFakeUpstreamHTTPProxy(t, true, "bob", "topsecret", httpsTarget.Listener.Addr().String())
	tlsURL, _ := url.Parse(corpTLS.URL)
	tlsURL.User = url.UserPassword("bob", "topsecret")

	proxyTLS, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, []string{"secret.example.com"}, tlsURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer proxyTLS.Close()
	proxyTLS.upstream.tlsCfg = &tls.Config{InsecureSkipVerify: true}

	proxyTLSURL, _ := url.Parse("http://" + proxyTLS.addr())
	httpsClient := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyTLSURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	resp, err = httpsClient.Get("https://api.example.com/secure")
	if err != nil {
		t.Fatalf("HTTPS CONNECT via TLS upstream proxy failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "via-corp-https:") {
		t.Fatalf("unexpected HTTPS response: %d %q", resp.StatusCode, string(body))
	}
	muTLS.Lock()
	if len(*seenTLS) != 1 || (*seenTLS)[0] != "CONNECT api.example.com:443" {
		t.Fatalf("unexpected upstream CONNECT log: %v", *seenTLS)
	}
	muTLS.Unlock()

	// Wrong credentials must fail without leaking password into EgressDenials.
	badURL, _ := url.Parse(corpHTTP.URL)
	badURL.User = url.UserPassword("alice", "SUPER_SECRET_PASSWORD")
	badProxy, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, nil, badURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer badProxy.Close()
	badProxyURL, _ := url.Parse("http://" + badProxy.addr())
	badClient := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(badProxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	if _, err := badClient.Get("https://api.example.com/fail"); err == nil {
		t.Fatal("expected auth failure on wrong upstream proxy password")
	}
	// Plain HTTP 407 must also be recorded as an EgressDenial without leaking credentials.
	if resp, err := badClient.Get("http://api.example.com/fail"); err != nil {
		t.Fatalf("unexpected transport error on plain HTTP 407: %v", err)
	} else {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 after upstream 407, got %d", resp.StatusCode)
		}
	}
	denials := badProxy.Denials()
	if len(denials) < 2 {
		t.Fatalf("expected both HTTPS and HTTP 407 denials recorded, got %+v", denials)
	}
	for _, d := range denials {
		if strings.Contains(d.Reason, "SUPER_SECRET_PASSWORD") {
			t.Fatalf("upstream proxy password leaked into denial: %+v", d)
		}
	}
}

func TestEgressProxyChainsThroughUpstreamSOCKS5Proxy(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "via-socks5-upstream")
	}))
	defer httpTarget.Close()

	socksAddr, seen, mu := startFakeUpstreamSOCKS5Proxy(t, "suser", "spass", httpTarget.Listener.Addr().String())
	upstreamURL := fmt.Sprintf("socks5h://suser:spass@%s", socksAddr)

	proxy, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, []string{"blocked.example.com"}, upstreamURL)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// 1. Plain HTTP client -> sandbox HTTP proxy -> upstream SOCKS5 proxy -> target.
	proxyURL, _ := url.Parse("http://" + proxy.addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := client.Get("http://api.example.com/socks")
	if err != nil {
		t.Fatalf("HTTP via upstream SOCKS5 failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "via-socks5-upstream" {
		t.Fatalf("unexpected HTTP body via upstream SOCKS5: %d %q", resp.StatusCode, string(body))
	}

	// 2. SOCKS5 client -> sandbox SOCKS5 proxy -> upstream SOCKS5 proxy -> target.
	conn, err := net.DialTimeout("tcp", proxy.addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte{0x05, 0x01, 0x00})
	var authResp [2]byte
	if _, err := io.ReadFull(conn, authResp[:]); err != nil || authResp != [2]byte{0x05, 0x00} {
		t.Fatalf("sandbox SOCKS5 greeting failed: %v %x", err, authResp)
	}
	host := "api.example.com"
	req := append([]byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}, []byte(host)...)
	req = append(req, 0x00, 80)
	_, _ = conn.Write(req)
	var rep [10]byte
	if _, err := io.ReadFull(conn, rep[:]); err != nil || rep[1] != 0x00 {
		t.Fatalf("sandbox SOCKS5 CONNECT via upstream SOCKS5 failed: %v %x", err, rep)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: api.example.com\r\nConnection: close\r\n\r\n")
	raw, _ := io.ReadAll(conn)
	if !strings.Contains(string(raw), "via-socks5-upstream") {
		t.Fatalf("unexpected SOCKS5-over-SOCKS5 payload: %q", string(raw))
	}

	// 3. Denied domain must never reach upstream SOCKS5 proxy.
	resp, err = client.Get("http://blocked.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for denied domain, got %d", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*seen) != 2 {
		t.Fatalf("expected exactly 2 allowed upstream SOCKS5 dials, got %v", *seen)
	}
	for _, s := range *seen {
		if s != "api.example.com:80" {
			t.Fatalf("unexpected upstream SOCKS5 target: %q", s)
		}
	}
}

func TestEgressProxyEnvUpstreamMode(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "via-env-proxy")
	}))
	defer httpTarget.Close()

	corpHTTP, _, _ := startFakeUpstreamHTTPProxy(t, false, "", "", httpTarget.Listener.Addr().String())
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	t.Setenv("HTTP_PROXY", corpHTTP.URL)
	t.Setenv("NO_PROXY", "bypass.example.com")

	proxy, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, nil, "env")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// Verify proxyForTarget routes api.example.com through HTTP_PROXY and bypasses NO_PROXY.
	gotProxy, err := proxy.upstream.proxyForTarget("api.example.com", "80")
	if err != nil || gotProxy == nil || gotProxy.String() != corpHTTP.URL {
		t.Fatalf("proxyForTarget(api.example.com:80) = %v, %v; want %s", gotProxy, err, corpHTTP.URL)
	}
	gotBypass, err := proxy.upstream.proxyForTarget("bypass.example.com", "80")
	if err != nil || gotBypass != nil {
		t.Fatalf("proxyForTarget(bypass.example.com:80) = %v, %v; want nil (NO_PROXY)", gotBypass, err)
	}

	proxyURL, _ := url.Parse("http://" + proxy.addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := client.Get("http://api.example.com/env")
	if err != nil {
		t.Fatalf("HTTP via env upstream proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "via-env-proxy" {
		t.Fatalf("unexpected response: %d %q", resp.StatusCode, string(body))
	}

	// Verify ALL_PROXY with uppercase SOCKS5H:// works in "env" mode while
	// still honoring NO_PROXY.
	socksAddr, _, _ := startFakeUpstreamSOCKS5Proxy(t, "", "", httpTarget.Listener.Addr().String())
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	t.Setenv("ALL_PROXY", "SOCKS5H://"+socksAddr)
	t.Setenv("NO_PROXY", "bypass.example.com")

	socksEnvProxy, err := startTCPEgressProxyWithUpstream([]string{"*.example.com"}, nil, "env")
	if err != nil {
		t.Fatal(err)
	}
	defer socksEnvProxy.Close()

	gotSocks, err := socksEnvProxy.upstream.proxyForTarget("api.example.com", "80")
	if err != nil || gotSocks == nil || gotSocks.Scheme != "socks5" || gotSocks.Host != socksAddr {
		t.Fatalf("ALL_PROXY SOCKS5H env resolution failed: %v, %v", gotSocks, err)
	}
	gotSocksBypass, err := socksEnvProxy.upstream.proxyForTarget("bypass.example.com", "80")
	if err != nil || gotSocksBypass != nil {
		t.Fatalf("ALL_PROXY NO_PROXY bypass failed: %v, %v", gotSocksBypass, err)
	}
	socksEnvURL, _ := url.Parse("http://" + socksEnvProxy.addr())
	socksClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(socksEnvURL)}}
	resp, err = socksClient.Get("http://api.example.com/all-proxy-socks5h")
	if err != nil {
		t.Fatalf("HTTP via env ALL_PROXY=SOCKS5H failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "via-env-proxy" {
		t.Fatalf("unexpected response via env ALL_PROXY=SOCKS5H: %d %q", resp.StatusCode, string(body))
	}
}
