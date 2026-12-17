package a2a

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"nekocode/internal/cleanup"
	utilhttp "nekocode/internal/httpx"
)

type connection struct {
	client            *a2aclient.Client
	endpoint          a2a.AgentInterface
	name, cardURL     string
	credentialBinding string
	soleInputMode     string
	auth              a2aclient.ServiceParams
	waitForCompletion bool
}

// Preserve the HTTP card bytes for the same routing and security parser used
// during discovery. The SDK handles the protocol envelope and RPC errors.
type extendedCardBodyKey struct{}

// The SDK reads complete JSON responses, including error bodies. Bound both.
type boundedTransport struct {
	base    *http.Transport
	binding a2a.TransportProtocol
	check   func() error
}

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.check != nil {
		if err := t.check(); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, fmt.Errorf("%w: %w", errSendPreflight, err)
		}
	}
	if t.binding == a2a.TransportProtocolHTTPJSON && req.Header.Get("A2A-Version") == "1.0" {
		req = req.Clone(req.Context())
		req.Header.Set("Accept", "application/a2a+json, application/json")
		if req.Body != nil {
			req.Header.Set("Content-Type", "application/a2a+json")
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &boundedBody{LimitedReader: io.LimitedReader{R: resp.Body, N: (8 << 20) + 1}, Closer: resp.Body}
	cardBody, _ := req.Context().Value(extendedCardBodyKey{}).(*[]byte)
	if cardBody != nil && resp.StatusCode == http.StatusOK {
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		*cardBody = data
		resp.Body = io.NopCloser(bytes.NewReader(data))
		resp.ContentLength = int64(len(data))
	}
	return resp, nil
}

type boundedBody struct {
	io.LimitedReader
	io.Closer
}

func (b *boundedBody) Read(p []byte) (int, error) {
	n, err := b.LimitedReader.Read(p)
	if b.N == 0 {
		return 0, fmt.Errorf("A2A response exceeds 8 MiB")
	}
	return n, err
}

func peerHTTPClient(binding a2a.TransportProtocol, check func() error, tlsConfig *tls.Config) *http.Client {
	base := utilhttp.SharedTransport
	if tlsConfig != nil {
		base = utilhttp.NewSharedTransport()
		base.TLSClientConfig = tlsConfig
		base.ForceAttemptHTTP2 = true
		// Each connect loads this peer's current certificate into a private transport.
		base.DisableKeepAlives = true
		// net/http also uses TLSClientConfig for handshakes with HTTPS proxies.
		// An HTTP CONNECT proxy tunnels the endpoint handshake. An HTTPS proxy
		// would also receive the client's certificate during its own handshake.
		if len(tlsConfig.Certificates) > 0 {
			proxy := base.Proxy
			base.Proxy = func(req *http.Request) (*url.URL, error) {
				u, err := proxy(req)
				if u != nil && strings.EqualFold(u.Scheme, "https") {
					return nil, fmt.Errorf("A2A client certificates with an HTTPS proxy require separate proxy TLS settings")
				}
				return u, err
			}
		}
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: boundedTransport{base: base, binding: binding, check: check}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var discoveryClient = peerHTTPClient("", nil, nil)

func (m *Manager) enabledAgent(alias string) (agentConfig, error) {
	return m.enabledSelection(alias, "")
}

func (m *Manager) enabledSelection(alias, revision string) (agentConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.loadErr != nil {
		return agentConfig{}, fmt.Errorf("A2A configuration: %w", m.loadErr)
	}
	if err := m.verifyMenuRevision(alias, revision); err != nil {
		return agentConfig{}, err
	}
	cfg, ok := m.agents[alias]
	if !ok {
		return agentConfig{}, fmt.Errorf("unknown A2A agent %q; use /a2a", alias)
	}
	if !cfg.enabled() {
		return agentConfig{}, fmt.Errorf("A2A agent %q is disabled", alias)
	}
	return cfg, nil
}

func (m *Manager) connect(ctx context.Context, alias string, bound *binding) (*connection, error) {
	cfg, err := m.enabledAgent(alias)
	if err != nil {
		return nil, err
	}
	return m.connectConfigured(ctx, alias, cfg, bound)
}

func (m *Manager) connectConfigured(ctx context.Context, alias string, cfg agentConfig, bound *binding) (*connection, error) {
	if bound != nil {
		if err := bound.checkConfig(cfg); err != nil {
			return nil, err
		}
	}
	public, err := m.discover(ctx, alias, cfg)
	if err != nil {
		return nil, err
	}
	card, _, err := m.effectiveCard(ctx, alias, cfg, public)
	if err != nil {
		return nil, err
	}
	return m.connectCard(ctx, alias, cfg, *card, bound)
}

func (m *Manager) discover(ctx context.Context, alias string, cfg agentConfig) (*a2a.AgentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.CardURL, nil)
	if err != nil {
		return nil, err
	}
	clientForCard := discoveryClient
	if auth := cfg.CardAuth; auth != nil {
		header, env, literal := auth.credential()
		var token string
		if auth.hasCredential() {
			token, err = readCredential(env, literal)
			if err != nil {
				return nil, err
			}
			value := token
			if !auth.usesAPIKey() {
				value = "Bearer " + token
			}
			req.Header.Set(header, value)
		}
		var discoveryTLS *tls.Config
		if auth.TLS != nil {
			discoveryTLS, err = auth.TLS.load(ctx, m.home)
			if err != nil {
				return nil, fmt.Errorf("%s.card_auth.tls: %w", alias, err)
			}
		}
		clientForCard = peerHTTPClient("", func() error {
			current, err := m.enabledAgent(alias)
			if err != nil {
				return err
			}
			if current.CardURL != cfg.CardURL || current.AllowHTTP != cfg.AllowHTTP || !reflect.DeepEqual(current.CardAuth, auth) || (env != "" && os.Getenv(env) != token) {
				return fmt.Errorf("A2A agent %q discovery settings changed", alias)
			}
			return nil
		}, discoveryTLS)
	}
	resp, err := clientForCard.Do(req)
	if err != nil {
		// The URL in net/http errors can contain a signed discovery query.
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		return nil, fmt.Errorf("discover %s: %w", alias, err)
	}
	defer cleanup.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s Agent Card: HTTP %d", alias, resp.StatusCode)
	}
	card, err := readAgentCard(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("invalid Agent Card: %w", err)
	}
	return card, nil
}

// Extended cards are scoped to the configured task identity. Resolve afresh so
// credential rotation or a change of permissions cannot reuse another session's card.
func (m *Manager) effectiveCard(ctx context.Context, alias string, cfg agentConfig, public *a2a.AgentCard) (*a2a.AgentCard, string, error) {
	if !public.Capabilities.ExtendedAgentCard {
		return public, "", nil
	}
	if !cfg.taskAuth().hasCredential() && (cfg.TLS == nil || cfg.TLS.CertFile == "") {
		return public, "Extended skills require a configured task credential.", nil
	}
	conn, err := m.connectCard(ctx, alias, cfg, *public, nil)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = conn.client.Destroy() }()
	var body []byte
	if conn.endpoint.ProtocolBinding != a2a.TransportProtocolGRPC {
		ctx = context.WithValue(ctx, extendedCardBodyKey{}, &body)
	}
	card, err := conn.client.GetExtendedAgentCard(conn.authenticated(ctx), &a2a.GetExtendedAgentCardRequest{})
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if errors.Is(err, a2a.ErrExtendedCardNotConfigured) || errors.Is(err, a2a.ErrMethodNotFound) || errors.Is(err, a2a.ErrUnsupportedOperation) {
		return public, "The peer does not provide an extended card. Showing the discovery card.", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read authenticated extended card: %w", err)
	}
	if body != nil {
		if conn.endpoint.ProtocolBinding == a2a.TransportProtocolJSONRPC {
			var rpc struct {
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(body, &rpc); err != nil {
				return nil, "", err
			}
			body = rpc.Result
		}
		card, err = readAgentCard(bytes.NewReader(body))
		if err != nil {
			return nil, "", fmt.Errorf("invalid extended Agent Card: %w", err)
		}
	}
	if card == nil {
		return nil, "", fmt.Errorf("agent returned an empty extended card")
	}
	return card, "", nil
}

func (m *Manager) connectCard(ctx context.Context, alias string, cfg agentConfig, card a2a.AgentCard, bound *binding) (*connection, error) {
	cardURL, err := url.Parse(cfg.CardURL)
	if err != nil {
		return nil, err
	}
	for _, ext := range card.Capabilities.Extensions {
		if ext.Required {
			return nil, fmt.Errorf("unsupported required A2A extension %q", ext.URI)
		}
	}
	if bound != nil {
		if !slices.ContainsFunc(card.SupportedInterfaces, func(endpoint *a2a.AgentInterface) bool {
			return endpoint != nil && *endpoint == bound.Endpoint
		}) {
			return nil, fmt.Errorf("original task endpoint is no longer advertised")
		}
		card.SupportedInterfaces = []*a2a.AgentInterface{&bound.Endpoint}
	}
	endpoint, err := selectEndpoint(&card, cardURL, cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", alias, err)
	}
	token, header, err := credential(&card, cfg)
	if err != nil {
		return nil, err
	}
	// Recheck after discovery and before each task request. Configuration may
	// change while discovery, a status check, or user interaction is in flight.
	credentialBinding := cfg.credentialBinding()
	_, env, _ := cfg.taskAuth().credential()
	check := func() error {
		current, err := m.enabledAgent(alias)
		if err != nil {
			return err
		}
		if current.CardURL != cfg.CardURL || current.AllowHTTP != cfg.AllowHTTP ||
			current.WaitForCompletion != cfg.WaitForCompletion ||
			current.credentialBinding() != credentialBinding ||
			(env != "" && os.Getenv(env) != token) {
			return fmt.Errorf("A2A agent %q connection settings changed", alias)
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	var taskTLS *tls.Config
	if cfg.TLS != nil {
		taskTLS, err = cfg.TLS.load(ctx, m.home)
		if err != nil {
			return nil, fmt.Errorf("%s.tls: %w", alias, err)
		}
	}
	client, err := newPeerClient(ctx, *endpoint, cardURL.Scheme, check, taskTLS)
	if err != nil {
		return nil, err
	}
	var auth a2aclient.ServiceParams
	if cfg.taskAuth().usesAPIKey() {
		auth = a2aclient.ServiceParams{header: {token}}
	} else if token != "" {
		auth = a2aclient.ServiceParams{"Authorization": {"Bearer " + token}}
	}
	return &connection{client: client, endpoint: *endpoint, cardURL: cfg.CardURL, name: card.Name, soleInputMode: soleInputMode(&card), auth: auth, waitForCompletion: cfg.WaitForCompletion, credentialBinding: credentialBinding}, nil
}

func newPeerClient(ctx context.Context, endpoint a2a.AgentInterface, cardScheme string, check func() error, tlsConfig *tls.Config) (*a2aclient.Client, error) {
	var transport a2aclient.FactoryOption
	if endpoint.ProtocolBinding == a2a.TransportProtocolGRPC {
		// The SDK expects a gRPC dial target. Keep the advertised URL in the binding.
		u, err := url.Parse(grpcServiceURL(endpoint.URL, cardScheme))
		if err != nil {
			return nil, err
		}
		endpoint.URL, transport = grpcTransport(u, check, tlsConfig)
	} else {
		transport = transportOption(&endpoint, peerHTTPClient(endpoint.ProtocolBinding, check, tlsConfig))
	}
	return a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{&endpoint}, a2aclient.WithDefaultsDisabled(), transport)
}

func transportOption(endpoint *a2a.AgentInterface, client *http.Client) a2aclient.FactoryOption {
	if endpoint.ProtocolBinding == a2a.TransportProtocolJSONRPC {
		return a2aclient.WithJSONRPCTransport(client)
	}
	return a2aclient.WithRESTTransport(client)
}

func supportedInterface(e *a2a.AgentInterface) bool {
	return e != nil && e.ProtocolVersion == "1.0" && (e.ProtocolBinding == a2a.TransportProtocolHTTPJSON || e.ProtocolBinding == a2a.TransportProtocolJSONRPC || e.ProtocolBinding == a2a.TransportProtocolGRPC)
}

// REST puts these identifiers in a URL path. JSON-RPC and gRPC carry them in messages.
func validIdentifier(protocol a2a.TransportProtocol, value string) bool {
	return value != "" && (protocol == a2a.TransportProtocolJSONRPC || protocol == a2a.TransportProtocolGRPC || safeSegment(value))
}

func selectEndpoint(card *a2a.AgentCard, cardURL *url.URL, cfg agentConfig) (*a2a.AgentInterface, error) {
	var reason error
	for _, endpoint := range card.SupportedInterfaces {
		if !supportedInterface(endpoint) {
			continue
		}
		serviceURL := endpoint.URL
		if endpoint.ProtocolBinding == a2a.TransportProtocolGRPC {
			serviceURL = grpcServiceURL(serviceURL, cardURL.Scheme)
		}
		if err := utilhttp.ValidateServiceURL(serviceURL, cfg.AllowHTTP); err != nil {
			reason = err
			continue
		}
		u, _ := url.Parse(serviceURL)
		switch {
		case u.RawQuery != "" || u.ForceQuery:
			reason = fmt.Errorf("A2A endpoint contains query parameters")
		case cardURL.Scheme == "https" && u.Scheme != "https":
			reason = fmt.Errorf("A2A endpoint would downgrade HTTPS")
		case cfg.TLS != nil && u.Scheme != "https":
			reason = fmt.Errorf("A2A task TLS requires a secure endpoint")
		case (cfg.taskAuth().hasCredential() || (cfg.TLS != nil && cfg.TLS.CertFile != "")) && !sameOrigin(u, cardURL):
			reason = fmt.Errorf("credentialed A2A endpoint must use the configured card origin")
		case endpoint.Tenant != "" && !validIdentifier(endpoint.ProtocolBinding, endpoint.Tenant):
			reason = fmt.Errorf("invalid A2A tenant")
		default:
			return endpoint, nil
		}
	}
	if reason != nil {
		return nil, reason
	}
	return nil, fmt.Errorf("no compatible A2A interface (expected 1.0 over HTTP+JSON, JSONRPC or GRPC)")
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func (c *connection) authenticated(ctx context.Context) context.Context {
	if c.auth == nil {
		return ctx
	}
	return a2aclient.AttachServiceParams(ctx, c.auth)
}

func safeSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\?#%\r\n")
}
