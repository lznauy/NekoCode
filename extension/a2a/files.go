package a2a

import (
	"encoding/base64"
	"fmt"
	"mime"
	"net/url"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// File references are passed through to the peer. No local file or URL is read.
func parseFilePart(value any) (*a2a.Part, error) {
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("file must be an object")
	}
	f := &a2a.Part{}
	for name, value := range fields {
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("file.%s must be a string", name)
		}
		switch name {
		case "media_type":
			if _, _, err := mime.ParseMediaType(s); err != nil || len(s) > maxPayloadBytes {
				return nil, fmt.Errorf("invalid file.media_type")
			}
			f.MediaType = s
		case "filename":
			f.Filename = s
		case "url":
			u, err := url.Parse(s)
			if len(s) > maxPayloadBytes || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(s, "\r\n\t ") {
				return nil, fmt.Errorf("file.url must be an absolute HTTP(S) URL without userinfo")
			}
			if f.Content != nil {
				return nil, fmt.Errorf("file requires exactly one of url and base64")
			}
			f.Content = a2a.URL(s)
		case "base64":
			if f.Content != nil {
				return nil, fmt.Errorf("file requires exactly one of url and base64")
			}
			if len(s) > base64.StdEncoding.EncodedLen(maxPayloadBytes) {
				return nil, fmt.Errorf("file exceeds 1 MiB")
			}
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, fmt.Errorf("file.base64 must contain valid base64")
			}
			f.Content = a2a.Raw(b)
		default:
			return nil, fmt.Errorf("unknown file field %q", name)
		}
	}
	if f.Content == nil {
		return nil, fmt.Errorf("file requires exactly one of url and base64")
	}
	return f, nil
}
