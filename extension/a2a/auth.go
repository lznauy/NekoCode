package a2a

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"nekocode/internal/secrets"
)

var credentialHeaderName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// Bind a saved reference to its configured discovery and task credentials.
// Environment-backed credentials and certificate files may rotate in place.
// For inline credentials a value change also changes the saved digest.
func (cfg agentConfig) credentialBinding() string {
	normalize := func(auth cardAuth) cardAuth {
		auth.APIKeyHeader = strings.ToLower(auth.APIKeyHeader)
		if auth.TLS != nil {
			files := *auth.TLS
			for _, path := range []*string{&files.CAFile, &files.CertFile, &files.KeyFile} {
				if *path != "" && !filepath.IsAbs(*path) {
					*path = filepath.Clean(*path)
				}
			}
			auth.TLS = &files
		}
		return auth
	}
	task := cfg.taskAuth()
	var discovery cardAuth
	if cfg.CardAuth != nil {
		discovery = *cfg.CardAuth
		if discovery.usesAPIKey() && discovery.APIKeyHeader == "" {
			discovery.APIKeyHeader = "X-API-Key"
		}
	}
	data, _ := json.Marshal([2]cardAuth{normalize(task), normalize(discovery)})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Custom headers are selected by local configuration and must match the card.
// Reserve transport, routing and protocol metadata for their respective clients.
func validAPIKeyHeader(header string) bool {
	if !credentialHeaderName.MatchString(header) {
		return false
	}
	name := strings.ToLower(header)
	for _, prefix := range []string{"a2a-", "content-", "proxy-", "x-forwarded-", "grpc-", "sec-"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	switch name {
	case "accept", "accept-encoding", "authorization", "connection", "cookie", "expect", "forwarded", "host", "keep-alive", "origin", "referer", "te", "trailer", "transfer-encoding", "upgrade", "user-agent", "via":
		return false
	}
	return !strings.HasSuffix(name, "-bin")
}

func commonAPIKeyHeader(header string) bool {
	switch strings.ToLower(header) {
	case "x-api-key", "api-key", "apikey", "x-goog-api-key", "ocp-apim-subscription-key", "x-auth-token":
		return true
	}
	return false
}

func credential(card *a2a.AgentCard, cfg agentConfig) (token, header string, err error) {
	var noHeader, bearer, named, needsCertificate bool
	hasCertificate := cfg.TLS != nil && cfg.TLS.CertFile != ""
	var keyHeaders []string
	for _, option := range card.SecurityRequirements {
		if len(option) == 0 {
			noHeader = true
			continue
		}
		named = true
		// Satisfy mTLS independently from a header credential within the
		// same alternative. Two header requirements cannot share one token.
		var headerScheme a2a.SecurityScheme
		hasHeader, usable := false, true
		for name := range option {
			scheme := card.SecuritySchemes[name]
			if _, ok := scheme.(a2a.MutualTLSSecurityScheme); ok {
				if !hasCertificate {
					needsCertificate = true
					usable = false
				}
				continue
			}
			if hasHeader {
				usable = false
				break
			}
			headerScheme, hasHeader = scheme, true
		}
		if !usable {
			continue
		}
		// This alternative only requires the configured client certificate.
		if !hasHeader {
			noHeader = true
			continue
		}
		switch scheme := headerScheme.(type) {
		case a2a.HTTPAuthSecurityScheme:
			bearer = bearer || strings.EqualFold(scheme.Scheme, "bearer")
		case a2a.OAuth2SecurityScheme:
			bearer = true // Caller provisions a bearer access token with the required scopes.
		case a2a.APIKeySecurityScheme:
			if scheme.Location != a2a.APIKeySecuritySchemeLocationHeader {
				continue
			}
			header := http.CanonicalHeaderKey(scheme.Name)
			if cfg.APIKeyHeader != "" {
				if !strings.EqualFold(cfg.APIKeyHeader, header) {
					continue
				}
			} else if !commonAPIKeyHeader(header) {
				continue
			}
			if !slices.Contains(keyHeaders, header) {
				keyHeaders = append(keyHeaders, header)
			}
		}
	}

	auth := cfg.taskAuth()
	_, env, literal := auth.credential()
	switch {
	case auth.usesAPIKey():
		switch {
		case slices.Contains(keyHeaders, "X-Api-Key"):
			header = "X-Api-Key" // Prefer the original default when the peer offers several keys.
		case len(keyHeaders) == 1:
			header = keyHeaders[0]
		case len(keyHeaders) == 0:
			return "", "", fmt.Errorf("agent does not advertise a matching API key header; for a custom header set api_key_header to the name in the Agent Card")
		default:
			return "", "", fmt.Errorf("agent advertises several API key headers; select one with api_key_header")
		}
	case cfg.TokenEnv != "" || cfg.BearerToken != "":
		if named && !bearer {
			return "", "", fmt.Errorf("agent does not advertise a compatible bearer authentication alternative")
		}
		header = "Authorization"
	case !named || noHeader:
		return "", "", nil
	case bearer:
		return "", "", fmt.Errorf("agent requires bearer_token or bearer_token_env")
	case len(keyHeaders) > 0:
		return "", "", fmt.Errorf("agent requires api_key or api_key_env")
	case needsCertificate:
		return "", "", fmt.Errorf("agent requires a client certificate: configure tls.cert_file and tls.key_file")
	default:
		return "", "", fmt.Errorf("agent requires an unsupported authentication scheme or a custom API key header")
	}
	token, err = readCredential(env, literal)
	return token, header, err
}

func validCredentialValue(token string) bool {
	return !strings.ContainsFunc(token, func(r rune) bool { return r < '!' || r > '~' })
}

func readCredential(env, token string) (string, error) {
	if env != "" {
		token = os.Getenv(env)
	}
	if token == "" {
		return "", fmt.Errorf("missing credential environment variable %s", env)
	}
	if !validCredentialValue(token) {
		return "", fmt.Errorf("invalid credential in %s", env)
	}
	secrets.Register(token)
	return token, nil
}
