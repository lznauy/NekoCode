package httpx

import (
	"fmt"
	"net/textproto"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// hopByHopHeaders must not be set through configuration: the transport
// manages them, and smuggling values there breaks framing or proxying.
var hopByHopHeaders = map[string]bool{
	"host": true, "content-length": true, "connection": true,
	"transfer-encoding": true, "upgrade": true, "te": true,
	"trailer": true, "proxy-connection": true, "proxy-authorization": true,
	"proxy-authenticate": true,
}

// NormalizeHeaders validates and canonicalizes user-configured HTTP headers.
// Keys are canonicalized the same way net/http does so injection can compare
// them against request headers. Values are trimmed of surrounding spaces.
func NormalizeHeaders(headers map[string]string) (map[string]string, error) {
	if len(headers) == 0 {
		return nil, nil
	}
	normalized := make(map[string]string, len(headers))
	for key, value := range headers {
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("header name must not be empty")
		}
		if !httpguts.ValidHeaderFieldName(key) {
			return nil, fmt.Errorf("header %q: invalid name", key)
		}
		canonical := textproto.CanonicalMIMEHeaderKey(key)
		if hopByHopHeaders[strings.ToLower(canonical)] {
			return nil, fmt.Errorf("header %q must not be set manually", canonical)
		}
		if !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("header %q contains an invalid control character", canonical)
		}
		if _, found := normalized[canonical]; found {
			return nil, fmt.Errorf("duplicate header %q", canonical)
		}
		normalized[canonical] = strings.TrimSpace(value)
	}
	return normalized, nil
}
