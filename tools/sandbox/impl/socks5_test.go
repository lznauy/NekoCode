package impl

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

func dialSOCKS5Domain(t *testing.T, proxyNet, proxyAddr, host string, port uint16) (net.Conn, byte) {
	t.Helper()
	conn, err := net.DialTimeout(proxyNet, proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		_ = conn.Close()
		t.Fatalf("write greeting: %v", err)
	}
	var greet [2]byte
	if _, err := io.ReadFull(conn, greet[:]); err != nil {
		_ = conn.Close()
		t.Fatalf("read greeting: %v", err)
	}
	if greet != [2]byte{0x05, 0x00} {
		_ = conn.Close()
		t.Fatalf("unexpected greeting reply: %v", greet)
	}
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	req = append(req, host...)
	req = binary.BigEndian.AppendUint16(req, port)
	if _, err := conn.Write(req); err != nil {
		_ = conn.Close()
		t.Fatalf("write connect: %v", err)
	}
	var rep [10]byte
	if _, err := io.ReadFull(conn, rep[:]); err != nil {
		_ = conn.Close()
		t.Fatalf("read reply: %v", err)
	}
	if rep[1] != socks5RepSuccess {
		_ = conn.Close()
		return nil, rep[1]
	}
	return conn, rep[1]
}

func TestEgressProxyDualProtocolHTTPAndSOCKS5(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "dual-protocol-ok")
	}))
	defer upstream.Close()

	domains := []string{"*.example.com"}
	denied := []string{"secret.example.com"}
	p, err := startTCPEgressProxy(domains, denied)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	if p.port() <= 0 {
		t.Fatalf("expected non-zero TCP proxy port, got %d", p.port())
	}
	p.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialEgress(ctx, address, domains, denied, func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host == "private.example.com" {
				return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}, func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
		})
	}

	// 1. SOCKS5 CONNECT to allowed wildcard subdomain succeeds (including after TCP half-close).
	conn, rep := dialSOCKS5Domain(t, "tcp", p.addr(), "api.example.com", 80)
	if rep != socks5RepSuccess || conn == nil {
		t.Fatalf("SOCKS5 allowed domain failed: rep=%d", rep)
	}
	defer testutil.Cleanup(t, conn.Close)
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: api.example.com\r\nConnection: close\r\n\r\n")
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	body, err := io.ReadAll(conn)
	if err != nil || !strings.Contains(string(body), "dual-protocol-ok") {
		t.Fatalf("SOCKS5 half-close tunnel response = %q, err=%v", string(body), err)
	}

	// 2. HTTP proxy on the exact same port also succeeds.
	httpConn, err := net.Dial("tcp", p.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, httpConn.Close)
	_, _ = io.WriteString(httpConn, "GET http://api.example.com/ HTTP/1.1\r\nHost: api.example.com\r\nConnection: close\r\n\r\n")
	httpResp, err := io.ReadAll(httpConn)
	if err != nil || !strings.Contains(string(httpResp), "dual-protocol-ok") {
		t.Fatalf("HTTP proxy response = %q, err=%v", string(httpResp), err)
	}

	// 3. SOCKS5 rejects denied domain, unauthorized domain, non-public SSRF IP, and disallowed port.
	for _, tc := range []struct {
		host string
		port uint16
	}{
		{"secret.example.com", 443},
		{"evil.org", 443},
		{"private.example.com", 443},
		{"api.example.com", 22},
	} {
		if c, rep := dialSOCKS5Domain(t, "tcp", p.addr(), tc.host, tc.port); rep == socks5RepSuccess || c != nil {
			if c != nil {
				_ = c.Close()
			}
			t.Errorf("SOCKS5 unexpectedly allowed %s:%d", tc.host, tc.port)
		}
	}

	// 4. SOCKS5 rejects raw IPv4 address (ATYP=0x01) so domain rules cannot be bypassed.
	rawConn, err := net.Dial("tcp", p.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rawConn.Close)
	_, _ = rawConn.Write([]byte{0x05, 0x01, 0x00})
	var greet [2]byte
	_, _ = io.ReadFull(rawConn, greet[:])
	_, _ = rawConn.Write([]byte{0x05, 0x01, 0x00, 0x01, 93, 184, 216, 34, 0x01, 0xbb})
	var repBuf [10]byte
	if _, err := io.ReadFull(rawConn, repBuf[:]); err != nil {
		t.Fatal(err)
	}
	if repBuf[1] != socks5RepNotAllowed {
		t.Fatalf("raw IPv4 reply = %d, want %d", repBuf[1], socks5RepNotAllowed)
	}

	// 5. All SOCKS5 rejections were captured in structured Denials().
	summary := formatEgressDenials(p.Denials())
	for _, want := range []string{
		"domain denied by secret.example.com",
		"evil.org:443",
		"non-public address",
		"SOCKS5 target must be a DNS domain",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("missing %q in SOCKS5 denial summary: %q", want, summary)
		}
	}
}
