package impl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/tools/netpolicy"
)

const maxRecordedEgressDenials = 16

// EgressDenial records a single request rejected by the sandbox egress proxy.
type EgressDenial struct {
	Target string
	Reason string
}

// Each invocation owns its proxy, policy, listeners and live tunnels.
type egressProxy struct {
	server       *http.Server
	transport    *http.Transport
	listener     net.Listener
	httpListener *chanListener
	dir          string
	allowed      []string
	denied       []string
	upstream     *upstreamProxyConfig
	mu           sync.Mutex
	conns        map[net.Conn]bool
	denials      []EgressDenial
	denialSeen   map[string]struct{}
	closed       bool
	once         sync.Once
}

type trackedRawConn struct {
	net.Conn
	owner *egressProxy
	once  sync.Once
}

func (c *trackedRawConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		c.owner.mu.Lock()
		delete(c.owner.conns, c)
		c.owner.mu.Unlock()
	})
	return err
}

type egressConnKey struct{}
type trackedEgressConn struct {
	net.Conn
	reader     *bufio.Reader
	prefix     []byte
	rawHost    string
	firstByte  byte
	hasFirst   bool
	headerRead bool
}

// Go's HTTP proxy parser replaces Host with the absolute URL's authority.
// Preserve the original Host before parsing, for an independent consistency check.
func (c *trackedEgressConn) Read(b []byte) (int, error) {
	if !c.headerRead {
		c.headerRead = true
		var src io.Reader = c.Conn
		if c.hasFirst {
			src = io.MultiReader(bytes.NewReader([]byte{c.firstByte}), c.Conn)
		}
		c.reader = bufio.NewReaderSize(src, 64<<10)
		for {
			rawLine, err := c.reader.ReadSlice('\n')
			line := string(rawLine)
			if err != nil {
				return 0, err
			}
			if len(c.prefix)+len(line) > 64<<10 {
				return 0, fmt.Errorf("proxy header too large")
			}
			c.prefix = append(c.prefix, line...)
			if line == "\r\n" {
				break
			}
			key, value, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(key, "Host") {
				c.rawHost = strings.TrimSpace(value)
			}
		}
	}
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.reader.Read(b)
}

type chanListener struct {
	addr net.Addr
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr: addr,
		ch:   make(chan net.Conn, 16),
		done: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }

func startEgressProxy(domains, denied []string) (*egressProxy, error) {
	return startEgressProxyWithUpstream(domains, denied, "")
}

func startEgressProxyWithUpstream(domains, denied []string, upstreamProxy string) (*egressProxy, error) {
	upstream, err := parseUpstreamProxy(upstreamProxy)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "nekocode-egress-")
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "proxy.sock"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return newEgressProxy(listener, dir, domains, denied, upstream), nil
}

func startTCPEgressProxy(domains, denied []string) (*egressProxy, error) {
	return startTCPEgressProxyWithUpstream(domains, denied, "")
}

func startTCPEgressProxyWithUpstream(domains, denied []string, upstreamProxy string) (*egressProxy, error) {
	upstream, err := parseUpstreamProxy(upstreamProxy)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return newEgressProxy(listener, "", domains, denied, upstream), nil
}

func newEgressProxy(listener net.Listener, dir string, domains, denied []string, upstream *upstreamProxyConfig) *egressProxy {
	allowed := netpolicy.Intersect(nil, domains)
	deniedSet := netpolicy.Union(nil, denied)
	p := &egressProxy{
		listener:     listener,
		httpListener: newChanListener(listener.Addr()),
		dir:          dir,
		allowed:      allowed,
		denied:       deniedSet,
		upstream:     upstream,
		conns:        map[net.Conn]bool{},
		denialSeen:   map[string]struct{}{},
	}
	directDial := (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	p.transport = &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialEgressWithUpstream(ctx, address, allowed, deniedSet, p.upstream, net.DefaultResolver.LookupNetIP, directDial)
	}, DisableKeepAlives: true, ResponseHeaderTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second}
	p.server = &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, egressConnKey{}, c.(*trackedEgressConn))
	}, Handler: http.HandlerFunc(p.serve)}
	go func() { _ = p.server.Serve(p.httpListener) }()
	go p.acceptLoop()
	return p
}

func (p *egressProxy) acceptLoop() {
	for {
		c, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed || len(p.conns) >= 128 {
			p.mu.Unlock()
			_ = c.Close()
			continue
		}
		raw := &trackedRawConn{Conn: c, owner: p}
		p.conns[raw] = true
		p.mu.Unlock()
		go p.dispatchConn(raw)
	}
}

func (p *egressProxy) dispatchConn(raw *trackedRawConn) {
	_ = raw.SetReadDeadline(time.Now().Add(10 * time.Second))
	var first [1]byte
	if _, err := io.ReadFull(raw, first[:]); err != nil {
		_ = raw.Close()
		return
	}
	_ = raw.SetReadDeadline(time.Time{})
	if first[0] == socks5Version {
		p.serveSOCKS5(raw)
		return
	}
	tc := &trackedEgressConn{Conn: raw, firstByte: first[0], hasFirst: true}
	select {
	case p.httpListener.ch <- tc:
	case <-p.httpListener.done:
		_ = tc.Close()
	}
}

func (p *egressProxy) socket() string {
	if p.dir == "" {
		return ""
	}
	return filepath.Join(p.dir, "proxy.sock")
}

func (p *egressProxy) addr() string {
	if p.listener == nil {
		return ""
	}
	return p.listener.Addr().String()
}

func (p *egressProxy) port() int {
	if tcpAddr, ok := p.listener.Addr().(*net.TCPAddr); ok {
		return tcpAddr.Port
	}
	return 0
}

func (p *egressProxy) recordDenial(target, reason string) {
	target = strings.TrimSpace(target)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	key := target + "\x00" + reason
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.denials) >= maxRecordedEgressDenials {
		return
	}
	if _, exists := p.denialSeen[key]; exists {
		return
	}
	p.denialSeen[key] = struct{}{}
	p.denials = append(p.denials, EgressDenial{Target: target, Reason: reason})
}

// Denials returns a snapshot of requests denied by this proxy, remaining
// readable after Close so callers can surface structured diagnostics.
func (p *egressProxy) Denials() []EgressDenial {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.denials) == 0 {
		return nil
	}
	out := make([]EgressDenial, len(p.denials))
	copy(out, p.denials)
	return out
}

func formatEgressDenials(denials []EgressDenial) string {
	if len(denials) == 0 {
		return ""
	}
	parts := make([]string, 0, len(denials))
	for _, d := range denials {
		if d.Target != "" && !strings.Contains(d.Reason, d.Target) {
			parts = append(parts, fmt.Sprintf("%s (%s)", d.Target, d.Reason))
		} else {
			parts = append(parts, d.Reason)
		}
	}
	return strings.Join(parts, "; ")
}
func (p *egressProxy) Close() {
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		connections := make([]net.Conn, 0, len(p.conns))
		for c := range p.conns {
			connections = append(connections, c)
		}
		p.mu.Unlock()
		if p.listener != nil {
			_ = p.listener.Close()
		}
		if p.httpListener != nil {
			_ = p.httpListener.Close()
		}
		_ = p.server.Close()
		for _, c := range connections {
			_ = c.Close()
		}
		p.transport.CloseIdleConnections()
		if p.dir != "" {
			_ = os.RemoveAll(p.dir)
		}
	})
}

var blockedEgressPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

func publicEgressAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range blockedEgressPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

type egressDenial struct{ message string }

func (e *egressDenial) Error() string { return e.message }
func denyEgress(format string, args ...any) error {
	return &egressDenial{message: fmt.Sprintf(format, args...)}
}

type egressLookup func(context.Context, string, string) ([]netip.Addr, error)
type egressDial func(context.Context, string, string) (net.Conn, error)

func dialEgress(ctx context.Context, address string, allowed, denied []string, lookup egressLookup, dial egressDial) (net.Conn, error) {
	host, port, err := authorizeEgressTarget(address, allowed, denied)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ips, err := lookup(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, denyEgress("egress denied for %s:%s: DNS lookup failed", host, port)
	}
	for _, ip := range ips {
		if !publicEgressAddress(ip) {
			return nil, denyEgress("egress denied for %s:%s: non-public address", host, port)
		}
	}
	for _, ip := range ips {
		conn, err := dial(ctx, "tcp", net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, denyEgress("egress connection failed for %s:%s", host, port)
}

func dialEgressWithUpstream(ctx context.Context, address string, allowed, denied []string, upstream *upstreamProxyConfig, lookup egressLookup, dial egressDial) (net.Conn, error) {
	host, port, err := authorizeEgressTarget(address, allowed, denied)
	if err != nil {
		return nil, err
	}
	if upstream != nil {
		proxyURL, proxyErr := upstream.proxyForTarget(host, port)
		if proxyErr != nil {
			return nil, denyEgress("egress upstream proxy invalid for %s:%s", host, port)
		}
		if proxyURL != nil {
			switch proxyURL.Scheme {
			case "http", "https":
				return dialViaHTTPProxy(ctx, proxyURL, net.JoinHostPort(host, port), upstream.tlsCfg)
			case "socks5", "socks5h":
				return dialViaSOCKS5Proxy(ctx, proxyURL, host, port)
			default:
				return nil, denyEgress("egress upstream proxy unsupported for %s:%s", host, port)
			}
		}
	}
	return dialEgress(ctx, address, allowed, denied, lookup, dial)
}

func canonicalEgressAuthority(authority, defaultPort string) (string, error) {
	host := authority
	port := defaultPort
	if strings.Contains(authority, ":") {
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil {
			return "", fmt.Errorf("invalid authority")
		}
	}
	host, err := netpolicy.NormalizeHost(host)
	if err != nil {
		return "", fmt.Errorf("invalid domain")
	}
	if port != defaultPort {
		return "", fmt.Errorf("port not permitted")
	}
	return net.JoinHostPort(host, port), nil
}
func stripProxyHeaders(h http.Header) {
	for _, v := range strings.Split(h.Get("Connection"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			h.Del(v)
		}
	}
	for _, key := range []string{"Proxy-Authorization", "Proxy-Authenticate", "Proxy-Connection", "Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(key)
	}
}
func (p *egressProxy) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	r.Close = true
	rawHost := r.Host
	if c, ok := r.Context().Value(egressConnKey{}).(*trackedEgressConn); ok {
		rawHost = c.rawHost
	}
	deny := func(target string, err error) {
		p.recordDenial(target, err.Error())
		http.Error(w, err.Error(), http.StatusForbidden)
	}
	if r.Method == http.MethodConnect {
		authority, err := canonicalEgressAuthority(r.Host, "443")
		original, originalErr := canonicalEgressAuthority(rawHost, "443")
		if originalErr != nil || original != authority {
			deny(r.Host, fmt.Errorf("egress denied: Host differs from CONNECT target"))
			return
		}
		if err != nil {
			deny(r.Host, fmt.Errorf("egress denied: invalid HTTPS target"))
			return
		}
		target, err := p.transport.DialContext(r.Context(), "tcp", authority)
		if err != nil {
			deny(authority, err)
			return
		}
		defer cleanup.Close(target)
		client, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer cleanup.Close(client)
		_ = client.SetDeadline(time.Now().Add(5 * time.Minute))
		_ = target.SetDeadline(time.Now().Add(5 * time.Minute))
		if _, err = buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if err = buffer.Flush(); err != nil {
			return
		}
		done := make(chan struct{})
		go func() { _, _ = io.Copy(target, buffer); closeWrite(target); close(done) }()
		_, _ = io.Copy(client, target)
		closeWrite(client)
		<-done
		return
	}
	if r.URL.Scheme != "http" || r.URL.User != nil {
		deny(r.URL.Host, fmt.Errorf("egress denied: only HTTP or HTTPS CONNECT supported"))
		return
	}
	authority, err := canonicalEgressAuthority(r.URL.Host, "80")
	if err != nil {
		deny(r.URL.Host, fmt.Errorf("egress denied: invalid HTTP target"))
		return
	}
	hostAuthority, err := canonicalEgressAuthority(rawHost, "80")
	if err != nil || hostAuthority != authority {
		deny(authority, fmt.Errorf("egress denied: Host differs from target"))
		return
	}
	request := r.Clone(r.Context())
	request.RequestURI = ""
	request.URL.Host = authority
	request.Host = authority
	stripProxyHeaders(request.Header)
	response, err := p.roundTripHTTP(request, authority)
	if err != nil {
		var rejected *egressDenial
		if errors.As(err, &rejected) {
			deny(authority, rejected)
		} else {
			deny(authority, fmt.Errorf("egress request failed for %s", authority))
		}
		return
	}
	defer cleanup.Close(response.Body)
	stripProxyHeaders(response.Header)
	for key, values := range response.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func (p *egressProxy) roundTripHTTP(request *http.Request, authority string) (*http.Response, error) {
	if p.upstream != nil {
		host, port, err := authorizeEgressTarget(authority, p.allowed, p.denied)
		if err != nil {
			return nil, err
		}
		proxyURL, err := p.upstream.proxyForTarget(host, port)
		if err != nil {
			return nil, denyEgress("egress upstream proxy invalid for %s", authority)
		}
		if proxyURL != nil && (proxyURL.Scheme == "http" || proxyURL.Scheme == "https") {
			dialer := &net.Dialer{Timeout: 10 * time.Second}
			tr := &http.Transport{
				Proxy: http.ProxyURL(proxyURL),
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, dialErr := dialer.DialContext(ctx, network, addr)
					if dialErr != nil {
						return nil, dialErr
					}
					return p.trackConn(c)
				},
				DisableKeepAlives:     true,
				ResponseHeaderTimeout: 30 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
			}
			if p.upstream.tlsCfg != nil {
				tr.TLSClientConfig = p.upstream.tlsCfg.Clone()
			}
			resp, rtErr := tr.RoundTrip(request)
			if rtErr != nil {
				tr.CloseIdleConnections()
				return nil, denyEgress("egress upstream proxy request failed for %s", authority)
			}
			if resp.StatusCode == http.StatusProxyAuthRequired {
				_ = resp.Body.Close()
				tr.CloseIdleConnections()
				return nil, denyEgress("egress upstream proxy rejected %s (status %d)", authority, resp.StatusCode)
			}
			return resp, nil
		}
	}
	return p.transport.RoundTrip(request)
}

func (p *egressProxy) trackConn(c net.Conn) (net.Conn, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = c.Close()
		return nil, net.ErrClosed
	}
	raw := &trackedRawConn{Conn: c, owner: p}
	p.conns[raw] = true
	p.mu.Unlock()
	return raw, nil
}

func closeWrite(conn net.Conn) {
	if conn == nil {
		return
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = conn.Close()
}
