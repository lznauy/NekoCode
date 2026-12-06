package types

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	nethttp "net/http"
	"strings"

	utilhttp "nekocode/util/http"
	"nekocode/util/sse"
)

// ErrStreamDone lets provider-specific parsers report a terminal SSE event
// without treating normal stream completion as an error.
var ErrStreamDone = errors.New("stream complete")

// PostJSON sends a JSON request. The caller owns the response body.
func PostJSON(ctx context.Context, client *nethttp.Client, url string, headers map[string]string, body any) (*nethttp.Response, error) {
	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodPost, url, bytes.NewBuffer(jsonBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	return client.Do(req)
}

// DoJSONRequest marshals body to JSON, sends an HTTP POST with the given
// headers, and returns the raw response bytes. Callers handle their own
// unmarshaling since different providers use different response shapes.
func DoJSONRequest(ctx context.Context, url string, headers map[string]string, body any) ([]byte, error) {
	resp, err := PostJSON(ctx, SharedHTTPClientTimeout, url, headers, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != nethttp.StatusOK {
		return nil, responseError(ctx, resp)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := providerResponseError(data); err != nil {
		return nil, err
	}
	return data, nil
}

func responseError(ctx context.Context, resp *nethttp.Response) error {
	const limit = 64 << 10
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(body) > limit {
		return utilhttp.NewHTTPError(resp.StatusCode, string(body[:limit])+" [truncated]")
	}
	return utilhttp.NewHTTPError(resp.StatusCode, string(body))
}

// StreamSSE reads an SSE stream from resp, extracts data payloads, and calls
// parseEvent for each one. Errors are sent to errCh (buffered, size 1).
// A terminal SSE event is required; complete may additionally accept a clean
// EOF after a provider-specific finish marker while retaining usage tail events.
// This function runs synchronously and blocks until the stream ends;
// the caller is responsible for launching it in a goroutine and managing
// the channel lifetimes (close tokenCh/errCh when this returns).
func StreamSSE(
	ctx context.Context,
	resp *nethttp.Response,
	tokenCh chan<- StreamToken,
	errCh chan<- error,
	parseEvent func(data string, tokenCh chan<- StreamToken) error,
	complete ...func() bool,
) {
	if err := ReadSSE(ctx, resp, tokenCh, parseEvent, complete...); err != nil {
		errCh <- err
	}
}

// ReadSSE consumes one response synchronously and returns its terminal error.
func ReadSSE(ctx context.Context, resp *nethttp.Response, tokenCh chan<- StreamToken,
	parseEvent func(string, chan<- StreamToken) error, complete ...func() bool) error {
	defer func() { _ = resp.Body.Close() }()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = resp.Body.Close()
		case <-done:
		}
	}()

	if resp.StatusCode != nethttp.StatusOK {
		return responseError(ctx, resp)
	}

	const maxEventBytes = 1024 * 1024
	scanner := bufio.NewScanner(resp.Body)
	var lines sseLines
	scanner.Split(lines.split)
	// A maximum-size payload still has room for the field prefix and framing.
	scanner.Buffer(make([]byte, 0, 64*1024), maxEventBytes+len("\ufeffdata: \r\n"))
	var event strings.Builder
	hasData := false
	firstLine := true
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Text()
		if firstLine {
			line = strings.TrimPrefix(line, "\ufeff")
			firstLine = false
		}
		if line != "" {
			data, ok := sse.SSELineData(line)
			if !ok {
				continue
			}
			extra := len(data)
			if hasData {
				extra++
			}
			if extra > maxEventBytes-event.Len() {
				return errors.New("SSE event exceeds 1 MiB limit")
			}
			if hasData {
				event.WriteByte('\n')
			}
			event.WriteString(data)
			hasData = true
			continue
		}
		if !hasData {
			continue
		}
		data := event.String()
		event.Reset()
		hasData = false
		if data == "[DONE]" {
			return nil
		}
		if err := parseEvent(data, tokenCh); err != nil {
			if errors.Is(err, ErrStreamDone) {
				return ctx.Err()
			}
			return err
		}
	}
	// SSE dispatches only at a blank line; an unfinished event is discarded.

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(complete) == 0 || !complete[0]() {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// A CR ends the line immediately. Its optional LF may arrive in a later read.
type sseLines struct{ afterCR bool }

func (lines *sseLines) split(data []byte, atEOF bool) (advance int, token []byte, err error) {
	start := 0
	if lines.afterCR && len(data) > 0 {
		lines.afterCR = false
		if data[0] == '\n' {
			start = 1
		}
	}
	if i := bytes.IndexAny(data[start:], "\r\n"); i >= 0 {
		end := start + i
		lines.afterCR = data[end] == '\r'
		return end + 1, data[start:end], nil
	}
	if atEOF && len(data) > start {
		return len(data), data[start:], nil
	}
	return start, nil, nil
}

// SendStreamToken lets a canceled consumer stop reading without stranding the producer.
func SendStreamToken(ctx context.Context, out chan<- StreamToken, token StreamToken) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	select {
	case out <- token:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StreamError preserves the provider error payload and maps its error type to
// the HTTP status contract consumed by retry classification.
func StreamError(data string) error {
	return providerResponseError([]byte(data))
}

// ErrorEnvelope is shared by ordinary responses and streaming events.
type ErrorEnvelope struct {
	Error json.RawMessage `json:"error"`
}

func providerResponseError(data []byte) error {
	var envelope ErrorEnvelope
	if json.Unmarshal(data, &envelope) != nil {
		return nil
	}
	return envelope.ResponseError(data)
}

func (envelope ErrorEnvelope) ResponseError(data []byte) error {
	if len(envelope.Error) == 0 || string(envelope.Error) == "null" {
		return nil
	}
	var detail struct {
		Type string `json:"type"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(envelope.Error, &detail)
	status := 400
	for _, code := range []string{detail.Type, detail.Code} {
		switch code {
		case "rate_limit_error", "rate_limit_exceeded":
			status = 429
		case "overloaded_error":
			status = 529
		case "api_error", "server_error", "internal_server_error":
			status = 500
		case "authentication_error", "invalid_api_key":
			status = 401
		case "permission_error":
			status = 403
		case "not_found_error":
			status = 404
		case "request_too_large":
			status = 413
		}
	}
	return utilhttp.NewHTTPError(status, string(data))
}
