package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	utilhttp "nekocode/internal/httpx"
	logger "nekocode/internal/logging"
)

var errOAuthRequiresSecureEndpoint = errors.New("MCP OAuth requires HTTPS or a literal loopback IP")

var errAuthorizationRequired = errors.New("MCP requires authorization")
var errLoginSuperseded = errors.New("MCP login superseded by a logout or newer login")

func RequiresAuthorization(err error) bool { return errors.Is(err, errAuthorizationRequired) }

type oauthHandler struct {
	ctx         context.Context
	cfg         ServerConfig
	name        string
	mu          sync.Mutex
	authorizeMu sync.Mutex
	superseded  bool // guarded by authorizeMu across transport retries
	source      oauth2.TokenSource
	loginID     string
	loaded      bool
	status      string
	authURL     string
	// oauthClient applies the MCP-derived network policy to every OAuth side
	// request (discovery, DCR, token exchange, refresh), so a public MCP
	// server cannot redirect them at local services.
	oauthClient *http.Client
	interactive bool
	scopes      []string
	openBrowser func(string) error
	// closed marks the owning connection as torn down. A token exchange
	// still in flight must not persist credentials for a logout that is
	// about to (or already did) remove them.
	closed bool
}

// LoginPrivate signs in to a role-private HTTP service.
func LoginPrivate(ctx context.Context, name string, cfg ServerConfig, scope, metadata string, showURL func(string)) error {
	if !cfg.privateCredential {
		return fmt.Errorf("private OAuth login requires a role-private service")
	}
	return LoginRoleService(ctx, name, cfg, scope, metadata, showURL)
}

// LoginRoleService uses the same scoped credential store as a bound role without
// starting the role, its other services or a model session.
func LoginRoleService(ctx context.Context, name string, cfg ServerConfig, scope, metadata string, showURL func(string)) error {
	if cfg.credentialName == "" || cfg.URL == "" || cfg.Command != "" {
		return fmt.Errorf("role OAuth login requires a scoped HTTP service")
	}
	cfg.authorizationScopes = strings.Fields(scope)
	if metadata != "" {
		if err := utilhttp.ValidateSecureURL(metadata); err != nil {
			return err
		}
	}
	cfg.interactive = true
	remote := newRemoteClient(name, cfg)
	defer cleanup.Close(remote)
	if showURL != nil {
		remote.auth.openBrowser = func(url string) error {
			showURL(url)
			return nil
		}
	}
	h := remote.auth
	if metadata == "" {
		if _, err := remote.ListTools(ctx); err != nil {
			return err
		}
		h.mu.Lock()
		authorized := h.source != nil
		h.mu.Unlock()
		if authorized {
			return nil
		}
	} else if err := h.load(ctx); err != nil {
		return err
	}
	// A public tool list can coexist with protected methods. Explicit login
	// must obtain a grant even when the service requests no named scope.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, nil)
	if err != nil {
		return err
	}
	header := make(http.Header)
	if metadata != "" {
		header.Set("WWW-Authenticate", "Bearer resource_metadata="+strconv.Quote(metadata))
	}
	if err := h.Authorize(ctx, req, &http.Response{StatusCode: http.StatusUnauthorized, Header: header, Body: http.NoBody}); err != nil {
		return err
	}
	_, err = remote.ListTools(ctx)
	return err
}

func newOAuthHandler(ctx context.Context, name string, cfg ServerConfig) *oauthHandler {
	var oauthClient *http.Client
	if utilhttp.ValidateSecureURL(cfg.URL) == nil {
		oauthClient = oauthHTTPClient(cfg.URL)
	}
	return &oauthHandler{ctx: ctx, cfg: cfg, name: name, oauthClient: oauthClient, interactive: cfg.interactive, scopes: append([]string(nil), cfg.authorizationScopes...), openBrowser: func(raw string) error { return openAuthorizationBrowser(ctx, raw) }}
}
func (h *oauthHandler) state() (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status, h.authURL
}
func (h *oauthHandler) setState(status, uri string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = status
	h.authURL = uri
}

// shutdown marks the handler's connection as torn down. remoteClient.Close
// calls it before the owner removes credentials, so an in-flight token
// exchange cannot recreate a login after logout.
func (h *oauthHandler) shutdown() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
}

func (h *oauthHandler) load(ctx context.Context) error {
	h.mu.Lock()
	done := h.loaded || h.oauthClient == nil
	reserve := h.interactive && h.cfg.credentialName != ""
	h.mu.Unlock()
	if done {
		return nil
	}
	if reserve {
		path, err := credentialPath(h.name, h.cfg)
		if err != nil {
			return err
		}
		// A peer may be refreshing or publishing credentials. Keep state and
		// shutdown accessible while the caller waits for this cross-process lock.
		return withCredentialLock(ctx, path, func() error { return h.loadCredentials(ctx, path) })
	}
	return h.loadCredentials(ctx, "")
}

func (h *oauthHandler) loadCredentials(ctx context.Context, reservationPath string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.closed {
		return context.Canceled
	}
	if h.loaded {
		return nil
	}
	// Explicit login must work even when persisted credentials are unusable.
	if h.interactive {
		// Publish the attempt before discovery. The CLI and default manager
		// can sign in or out independently, including across processes.
		if reservationPath != "" {
			h.loginID = rand.Text()
			if err := fs.WritePrivateAtomic(reservationPath+".login", []byte(h.loginID)); err != nil {
				return err
			}
		}
		h.restoreScopesLocked()
		h.loaded = true
		return nil
	}
	path, err := credentialPath(h.name, h.cfg)
	if err != nil {
		return err
	}
	saved, err := readCredential(path)
	if err != nil {
		return err
	}
	if saved != nil {
		saved.registerSecrets()
		h.scopes = unionOAuthScopes(h.scopes, saved.Config.Scopes)
		ctx := context.WithValue(h.ctx, oauth2.HTTPClient, h.oauthClient)
		h.source = &persistentTokenSource{source: saved.Config.TokenSource(ctx, &saved.Token), cfg: saved.Config, token: saved.Token, path: path, ctx: ctx, generation: saved.Generation}
	}
	h.loaded = true
	return nil
}
func (h *oauthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	h.mu.Lock()
	source := h.source
	h.mu.Unlock()
	if source == nil {
		return nil, nil
	}
	token, err := source.Token()
	if err != nil {
		if errors.Is(err, errAuthorizationRequired) {
			// The token source removes rejected grants while holding the store
			// lock. A different generation only invalidates this memory state.
			h.mu.Lock()
			if h.source == source {
				h.source = nil
				// Write both fields directly: h.mu is already held here and a
				// stale auth URL would hand the UI a dead callback link.
				h.status = StatusAuthRequired
				h.authURL = ""
			}
			h.mu.Unlock()
			return nil, nil
		}
		// Do not expose token endpoint response bodies, which may contain secrets.
		return nil, fmt.Errorf("MCP token refresh failed; retry or reauthorize")
	}
	return oauth2.StaticTokenSource(token), nil
}
func (h *oauthHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden {
		challenges, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
		insufficient := false
		for _, challenge := range challenges {
			if challenge.Scheme == "bearer" && challenge.Params["error"] == "insufficient_scope" {
				insufficient = true
			}
		}
		if !insufficient {
			_ = resp.Body.Close()
			return fmt.Errorf("MCP access denied")
		}
	}
	if h.oauthClient == nil {
		_ = resp.Body.Close()
		return errOAuthRequiresSecureEndpoint
	}
	h.rememberChallengeScopes(resp)
	h.authorizeMu.Lock()
	defer h.authorizeMu.Unlock()
	if h.superseded {
		_ = resp.Body.Close()
		return errLoginSuperseded
	}
	h.mu.Lock()
	interactive := h.interactive
	h.interactive = false
	h.mu.Unlock()
	if !interactive {
		_ = resp.Body.Close()
		h.setState(StatusAuthRequired, "")
		if h.cfg.credentialName != "" && h.name == h.cfg.credentialName {
			scopes := strings.Join(h.authorizationScopes(), " ")
			hint := "use role mcp-login"
			if scopes != "" {
				hint += fmt.Sprintf(" --scope %q", scopes)
			}
			challenges, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
			for _, ch := range challenges {
				if uri := ch.Params["resource_metadata"]; ch.Scheme == "bearer" && uri != "" && utilhttp.ValidateSecureURL(uri) == nil {
					hint += fmt.Sprintf(" --resource-metadata %q", uri)
					break
				}
			}
			return fmt.Errorf("%w: %s", errAuthorizationRequired, hint)
		}
		return fmt.Errorf("%w; use the Authorize button or /mcp-login <name>", errAuthorizationRequired)
	}
	defer func() {
		status, _ := h.state()
		if status == StatusAuthorizing {
			h.setState(StatusAuthRequired, "")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.cfg.OAuthCallbackPort)))
	if err != nil {
		_ = resp.Body.Close()
		return fmt.Errorf("start OAuth callback: %w", err)
	}
	defer cleanup.Close(listener)
	callbackURL := "http://" + listener.Addr().String() + "/oauth/callback"
	config := &auth.AuthorizationCodeHandlerConfig{
		RedirectURL: callbackURL, RequestRefreshToken: true, Client: h.oauthClient,
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "NekoCode", RedirectURIs: []string{callbackURL}, GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}, TokenEndpointAuthMethod: "none",
		}},
	}
	if h.cfg.OAuthClientID != "" {
		credentials := &oauthex.ClientCredentials{ClientID: h.cfg.OAuthClientID}
		if h.cfg.OAuthClientSecret != "" {
			// Confidential client: GitHub-style servers that skip DCR demand
			// the secret at the token endpoint even with PKCE in play.
			credentials.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: h.cfg.OAuthClientSecret}
		}
		config.PreregisteredClient = credentials
	}
	if h.cfg.OAuthClientMetadataURL != "" {
		config.ClientIDMetadataDocumentConfig = &auth.ClientIDMetadataDocumentConfig{URL: h.cfg.OAuthClientMetadataURL}
	}
	config.AuthorizationCodeFetcher = func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		if err := utilhttp.ValidateSecureURL(args.URL); err != nil {
			return nil, err
		}
		return h.receiveCode(ctx, listener, args.URL)
	}
	config.NewTokenSource = func(_ context.Context, cfg *oauth2.Config, token *oauth2.Token) (oauth2.TokenSource, error) {
		path, err := credentialPath(h.name, h.cfg)
		if err != nil {
			return nil, err
		}
		refreshCtx := context.WithValue(h.ctx, oauth2.HTTPClient, h.oauthClient)
		source := &persistentTokenSource{source: cfg.TokenSource(refreshCtx, token), cfg: *cfg, token: *token, path: path, ctx: refreshCtx, generation: rand.Text()}
		err = withCredentialLock(ctx, path, func() error {
			if h.cfg.credentialName != "" {
				current, err := os.ReadFile(path + ".login")
				if os.IsNotExist(err) || (err == nil && string(current) != h.loginID) {
					return errLoginSuperseded
				}
				if err != nil {
					return err
				}
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.closed {
				return fmt.Errorf("MCP connection closed during authorization")
			}
			if err := writeCredentialLocked(path, credentialRecord{Config: *cfg, Token: *token, Generation: source.generation}); err != nil {
				return err
			}
			h.source = source
			return nil
		})
		if err != nil {
			return nil, err
		}
		return source, nil
	}
	handler, err := auth.NewAuthorizationCodeHandler(config)
	if err != nil {
		_ = resp.Body.Close()
		logger.Log("mcp %s authorize setup: %v", h.name, err)
		return err
	}
	h.setState(StatusAuthorizing, "")
	if err := handler.Authorize(ctx, req, h.withAuthorizationScopes(resp)); err != nil {
		logger.Log("%s", authorizationFailureLog(h.name, err))
		if errors.Is(err, errLoginSuperseded) {
			h.superseded = true
			return errLoginSuperseded
		}
		// SDK errors can include token exchange bodies. Keep them out of health/model output.
		if ctx.Err() != nil {
			return fmt.Errorf("MCP authorization cancelled or timed out")
		}
		return fmt.Errorf("MCP authorization failed; check client registration and retry")
	}
	h.setState("", "")
	return nil
}

func authorizationFailureLog(name string, err error) string {
	// The SDK can include arbitrary token endpoint response text in err.Error().
	var response *oauth2.RetrieveError
	if errors.As(err, &response) && response.Response != nil {
		return fmt.Sprintf("mcp %s authorize failed (error_type=%T, HTTP %d)", name, response, response.Response.StatusCode)
	}
	return fmt.Sprintf("mcp %s authorize failed (error_type=%T)", name, err)
}
func (h *oauthHandler) receiveCode(ctx context.Context, listener net.Listener, authorizationURL string) (*auth.AuthorizationResult, error) {
	parsed, err := url.Parse(authorizationURL)
	if err != nil {
		return nil, err
	}
	expected := parsed.Query().Get("state")
	if expected == "" {
		return nil, fmt.Errorf("missing OAuth state")
	}
	type callback struct {
		result *auth.AuthorizationResult
		err    error
	}
	result := make(chan callback, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(expected)) != 1 {
			http.Error(w, "Invalid OAuth state", 400)
			return
		}
		reply := callback{result: &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}}
		if q.Get("error") != "" {
			reply.err = fmt.Errorf("authorization denied")
		}
		if reply.err == nil && reply.result.Code == "" {
			http.Error(w, "Missing authorization code", 400)
			return
		}
		select {
		case result <- reply:
			_, _ = fmt.Fprint(w, "Authorization response received. Return to NekoCode to check the connection.")
		default:
			http.Error(w, "Callback already received", http.StatusConflict)
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer cleanup.Close(server)
	go func() { _ = server.Serve(listener) }()
	h.setState(StatusAuthorizing, authorizationURL)
	// A failed desktop opener still leaves a usable manual URL in the UI/TUI.
	go func() { _ = h.openBrowser(authorizationURL) }()
	select {
	case reply := <-result:
		// The callback handler still has to finish writing the browser's
		// response. Close would abort that connection and intermittently EOF.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		return reply.result, reply.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// LogoutPrivate signs out of a role-private HTTP service.
func LogoutPrivate(name string, cfg ServerConfig) error {
	if !cfg.privateCredential {
		return fmt.Errorf("private logout requires a role-private service")
	}
	return LogoutRoleService(name, cfg)
}

// LogoutRoleService clears only the selected connection's local login, even offline.
func LogoutRoleService(name string, cfg ServerConfig) error {
	if cfg.credentialName == "" || cfg.URL == "" || cfg.Command != "" {
		return fmt.Errorf("role logout requires a scoped HTTP service")
	}
	return forgetCredential(name, cfg)
}

func forgetCredential(name string, cfg ServerConfig) error {
	path, err := credentialPath(name, cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return withCredentialLock(ctx, path, func() error {
		if cfg.credentialName != "" {
			if err := os.Remove(path + ".login"); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	})
}
