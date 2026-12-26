package impl

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"

	"nekocode/tools/netpolicy"
)

type upstreamProxyConfig struct {
	explicit *url.URL
	envFunc  func(*url.URL) (*url.URL, error)
	tlsCfg   *tls.Config
}

func parseUpstreamProxy(raw string) (*upstreamProxyConfig, error) {
	normalized, err := netpolicy.NormalizeUpstreamProxy(raw)
	if err != nil {
		return nil, err
	}
	if normalized == "" {
		return nil, nil
	}
	if normalized == "env" {
		httpProxy := normalizeEnvProxyForHTTPProxy(firstEnv("HTTP_PROXY", "http_proxy"))
		httpsProxy := normalizeEnvProxyForHTTPProxy(firstEnv("HTTPS_PROXY", "https_proxy"))
		allProxy := normalizeEnvProxyForHTTPProxy(firstEnv("ALL_PROXY", "all_proxy"))
		noProxy := firstEnv("NO_PROXY", "no_proxy")
		if httpProxy == "" {
			httpProxy = allProxy
		}
		if httpsProxy == "" {
			httpsProxy = allProxy
		}
		cfg := &httpproxy.Config{
			HTTPProxy:  httpProxy,
			HTTPSProxy: httpsProxy,
			NoProxy:    noProxy,
		}
		return &upstreamProxyConfig{envFunc: cfg.ProxyFunc()}, nil
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return nil, err
	}
	return &upstreamProxyConfig{explicit: u}, nil
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

// normalizeEnvProxyForHTTPProxy works around golang.org/x/net/http/httpproxy
// only recognizing exact lowercase "http", "https", and "socks5" schemes
// (otherwise it mangles "socks5h://..." or "HTTP://..." by prepending "http://").
// Our SOCKS5 dialer always uses remote domain resolution (ATYP=0x03) for both
// socks5 and socks5h, so mapping socks5h -> socks5 preserves exact semantics.
func normalizeEnvProxyForHTTPProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	idx := strings.Index(raw, "://")
	if idx <= 0 {
		return raw
	}
	scheme := strings.ToLower(raw[:idx])
	if scheme == "socks5h" {
		scheme = "socks5"
	}
	return scheme + raw[idx:]
}

func (c *upstreamProxyConfig) proxyForTarget(host, port string) (*url.URL, error) {
	if c == nil {
		return nil, nil
	}
	if c.explicit != nil {
		return c.explicit, nil
	}
	scheme := "http"
	if port == "443" {
		scheme = "https"
	}
	proxyURL, err := c.envFunc(&url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port)})
	if err != nil || proxyURL == nil {
		return nil, err
	}
	normalized, err := netpolicy.NormalizeUpstreamProxy(proxyURL.String())
	if err != nil {
		return nil, err
	}
	return url.Parse(normalized)
}

func authorizeEgressTarget(address string, allowed, denied []string) (string, string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || (port != "80" && port != "443") {
		return "", "", denyEgress("egress denied: invalid target or port")
	}
	host, err = netpolicy.NormalizeHost(host)
	if err != nil {
		return "", "", denyEgress("egress denied: target must be a DNS domain")
	}
	if ok, deniedBy := netpolicy.Allowed(host, allowed, denied); !ok {
		if deniedBy != "" {
			return "", "", denyEgress("egress denied for %s:%s: domain denied by %s", host, port, deniedBy)
		}
		return "", "", denyEgress("egress denied for %s:%s: domain not authorized", host, port)
	}
	return host, port, nil
}

func proxyHostPort(u *url.URL, defaultPort string) string {
	if u.Port() != "" {
		return u.Host
	}
	return net.JoinHostPort(u.Hostname(), defaultPort)
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

func handshakeDeadline(ctx context.Context) time.Time {
	fallback := time.Now().Add(15 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(fallback) {
		return d
	}
	return fallback
}

func dialViaHTTPProxy(ctx context.Context, proxyURL *url.URL, targetAuthority string, tlsCfg *tls.Config) (net.Conn, error) {
	defaultPort := "80"
	if proxyURL.Scheme == "https" {
		defaultPort = "443"
	}
	rawConn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", proxyHostPort(proxyURL, defaultPort))
	if err != nil {
		return nil, denyEgress("egress upstream proxy connection failed for %s", targetAuthority)
	}
	var conn net.Conn = rawConn
	if proxyURL.Scheme == "https" {
		var cfg *tls.Config
		if tlsCfg != nil {
			cfg = tlsCfg.Clone()
		} else {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		if cfg.ServerName == "" {
			cfg.ServerName = proxyURL.Hostname()
		}
		tlsConn := tls.Client(rawConn, cfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, denyEgress("egress upstream proxy TLS handshake failed for %s", targetAuthority)
		}
		conn = tlsConn
	}

	_ = conn.SetDeadline(handshakeDeadline(ctx))
	var req strings.Builder
	fmt.Fprintf(&req, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", targetAuthority, targetAuthority)
	if proxyURL.User != nil {
		user := proxyURL.User.Username()
		pass, _ := proxyURL.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		fmt.Fprintf(&req, "Proxy-Authorization: Basic %s\r\n", cred)
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		_ = conn.Close()
		return nil, denyEgress("egress upstream proxy write failed for %s", targetAuthority)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, denyEgress("egress upstream proxy handshake failed for %s", targetAuthority)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, denyEgress("egress upstream proxy rejected %s (status %d)", targetAuthority, resp.StatusCode)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

func dialViaSOCKS5Proxy(ctx context.Context, proxyURL *url.URL, host, portStr string) (net.Conn, error) {
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 || len(host) == 0 || len(host) > 255 {
		return nil, denyEgress("egress denied: invalid target or port")
	}
	targetAuthority := net.JoinHostPort(host, portStr)
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", proxyHostPort(proxyURL, "1080"))
	if err != nil {
		return nil, denyEgress("egress upstream SOCKS5 connection failed for %s", targetAuthority)
	}
	_ = conn.SetDeadline(handshakeDeadline(ctx))

	const socks5AuthUserPass = 0x02
	var greeting []byte
	if proxyURL.User != nil {
		greeting = []byte{socks5Version, 0x02, socks5AuthNone, socks5AuthUserPass}
	} else {
		greeting = []byte{socks5Version, 0x01, socks5AuthNone}
	}
	if _, err := conn.Write(greeting); err != nil {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 handshake failed for %s", targetAuthority)
	}
	var choice [2]byte
	if _, err := io.ReadFull(conn, choice[:]); err != nil || choice[0] != socks5Version {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 handshake failed for %s", targetAuthority)
	}
	switch choice[1] {
	case socks5AuthNone:
	case socks5AuthUserPass:
		if proxyURL.User == nil {
			_ = conn.Close()
			return nil, denyEgress("egress upstream SOCKS5 authentication required for %s", targetAuthority)
		}
		user := proxyURL.User.Username()
		pass, _ := proxyURL.User.Password()
		if len(user) > 255 || len(pass) > 255 {
			_ = conn.Close()
			return nil, denyEgress("egress upstream SOCKS5 credentials too long")
		}
		authReq := make([]byte, 0, 3+len(user)+len(pass))
		authReq = append(authReq, 0x01, byte(len(user)))
		authReq = append(authReq, user...)
		authReq = append(authReq, byte(len(pass)))
		authReq = append(authReq, pass...)
		if _, err := conn.Write(authReq); err != nil {
			_ = conn.Close()
			return nil, denyEgress("egress upstream SOCKS5 authentication failed for %s", targetAuthority)
		}
		var authResp [2]byte
		if _, err := io.ReadFull(conn, authResp[:]); err != nil || authResp[0] != 0x01 || authResp[1] != 0x00 {
			_ = conn.Close()
			return nil, denyEgress("egress upstream SOCKS5 authentication failed for %s", targetAuthority)
		}
	default:
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 authentication rejected for %s", targetAuthority)
	}

	req := make([]byte, 0, 7+len(host))
	req = append(req, socks5Version, socks5CmdConnect, 0x00, socks5AtypDomain, byte(len(host)))
	req = append(req, host...)
	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], uint16(portNum))
	req = append(req, portBuf[:]...)
	if _, err := conn.Write(req); err != nil {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 request failed for %s", targetAuthority)
	}

	var replyHdr [4]byte
	if _, err := io.ReadFull(conn, replyHdr[:]); err != nil || replyHdr[0] != socks5Version {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 reply failed for %s", targetAuthority)
	}
	if replyHdr[1] != socks5RepSuccess {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 rejected %s (code %d)", targetAuthority, replyHdr[1])
	}
	var drainLen int
	switch replyHdr[3] {
	case socks5AtypIPv4:
		drainLen = 4 + 2
	case socks5AtypIPv6:
		drainLen = 16 + 2
	case socks5AtypDomain:
		var lenBuf [1]byte
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			_ = conn.Close()
			return nil, denyEgress("egress upstream SOCKS5 reply truncated for %s", targetAuthority)
		}
		drainLen = int(lenBuf[0]) + 2
	default:
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 reply invalid for %s", targetAuthority)
	}
	if _, err := io.CopyN(io.Discard, conn, int64(drainLen)); err != nil {
		_ = conn.Close()
		return nil, denyEgress("egress upstream SOCKS5 reply truncated for %s", targetAuthority)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
