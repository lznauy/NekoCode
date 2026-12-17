package modelretry_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	utilhttp "nekocode/internal/httpx"
	"nekocode/internal/modelretry"
	"nekocode/provider/types"
)

func TestProviderCooldownReplay(t *testing.T) {
	for _, tc := range []struct {
		name, header, value string
		status              int
		window, cancelAfter time.Duration
		wantTimes           []time.Duration
		success             bool
	}{
		{"seconds", "Retry-After", "2", 429, 2 * time.Second, 0, []time.Duration{0, 2 * time.Second}, true},
		{"date", "Retry-After", "date", 503, 2 * time.Second, 0, []time.Duration{0, 2 * time.Second}, true},
		{"milliseconds", "retry-after-ms", "1250", 429, 1250 * time.Millisecond, 0, []time.Duration{0, 1250 * time.Millisecond}, true},
		{"malformed", "Retry-After", "later", 429, time.Second, 0, []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond}, true},
		{"shorter_than_backoff", "Retry-After-Ms", "50", 429, 50 * time.Millisecond, 0, []time.Duration{0, 500 * time.Millisecond}, true},
		{"overflow", "Retry-After", "99999999999999999999999999", 429, time.Minute, 0, []time.Duration{0}, false},
		{"exceeds_budget", "Retry-After", "60", 429, time.Minute, 0, []time.Duration{0}, false},
		{"cancelled", "Retry-After", "4", 429, 4 * time.Second, time.Second, []time.Duration{0}, false},
		{"terminal", "Retry-After", "2", 403, 2 * time.Second, 0, []time.Duration{0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx := t.Context()
				if tc.cancelAfter > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.cancelAfter)
					defer cancel()
				}
				var attempts []time.Duration
				err := modelretry.Retry(ctx, modelretry.Default(), func() error {
					elapsed := time.Since(start)
					attempts = append(attempts, elapsed)
					if elapsed >= tc.window {
						return nil
					}
					resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("busy"))}
					value := tc.value
					if value == "date" {
						value = start.Add(tc.window).UTC().Format(http.TimeFormat)
					}
					resp.Header.Set(tc.header, value)
					return types.ReadSSE(ctx, resp, nil, nil)
				})
				t.Logf("request times %v; success %t", attempts, err == nil)
				if !slices.Equal(attempts, tc.wantTimes) || (err == nil) != tc.success {
					t.Fatalf("attempts %v, err %v", attempts, err)
				}
				if tc.cancelAfter > 0 && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("lost deadline: %v", err)
				}
				var he *utilhttp.HTTPError
				if !tc.success && tc.cancelAfter == 0 && (!errors.As(err, &he) || he.StatusCode != tc.status) {
					t.Fatalf("lost provider status: %v", err)
				}
			})
		})
	}
}
