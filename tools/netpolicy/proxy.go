package netpolicy

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// NormalizeUpstreamProxy validates and canonicalizes a sandbox upstream proxy
// setting. Empty string disables upstream proxy chaining; "env" delegates to
// host HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY variables; otherwise
// an explicit http, https, socks5, or socks5h proxy URL is required.
func NormalizeUpstreamProxy(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.EqualFold(trimmed, "env") {
		return "env", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid upstream_proxy: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", fmt.Errorf("upstream_proxy %q: unsupported scheme %q (want http, https, socks5, socks5h, or \"env\")", u.Redacted(), u.Scheme)
	}
	if u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("upstream_proxy %q: missing host or empty port", u.Redacted())
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return "", fmt.Errorf("upstream_proxy %q: invalid port %q", u.Redacted(), portStr)
		}
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("upstream_proxy %q: must not include a path, query, or fragment", u.Redacted())
	}
	u.Scheme = scheme
	u.Path = ""
	return u.String(), nil
}
