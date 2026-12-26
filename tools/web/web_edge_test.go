package web

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsPrivateIPMatrix(t *testing.T) {
	cases := []struct {
		ip      string
		private bool
	}{
		{"127.0.0.1", true},
		{"10.0.0.1", true},
		{"172.16.0.1", true},
		{"192.168.1.1", true},
		{"169.254.169.254", true},
		{"100.64.0.1", true},
		{"100.127.255.254", true},
		{"100.128.0.1", false},
		{"198.18.0.1", true},
		{"198.19.255.254", true},
		{"198.20.0.1", false},
		{"224.0.0.1", true},
		{"0.0.0.0", true},
		{"::1", true},
		{"fe80::1", true},
		{"fc00::1", true},
		{"fec0::1", true},
		{"ff02::1", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:10.0.0.1", true},
		{"::ffff:100.64.0.1", true},
		{"::ffff:198.18.0.1", true},
		{"::ffff:93.184.216.34", false},
		{"93.184.216.34", false},
		{"8.8.8.8", false},
		{"2606:2800:220:1:248:1893:25c8:1946", false},
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", tc.ip)
		}
		if got := isPrivateIP(ip); got != tc.private {
			t.Errorf("isPrivateIP(%s) = %v, want %v", tc.ip, got, tc.private)
		}
	}
}

func TestHTML2MDHugeAttributePayloadAndSkippedScript(t *testing.T) {
	// Huge attribute payload must trigger the escaped byte limit.
	hugeAttr := `<div data-payload="` + strings.Repeat("x", maxHTMLMarkdownBytes+1) + `"><p>ok</p></div>`
	if got, err := testMarkdown(context.Background(), hugeAttr); err == nil || got != "" {
		t.Fatalf("huge attribute bypassed limit: len=%d err=%v", len(got), err)
	}

	// Large skipped <script> should not pollute output while keeping visible content.
	withScript := `<html><body><script>` + strings.Repeat("var x=1;", 50000) + `</script><article><h1>Title</h1><p>Body</p></article></body></html>`
	got, err := testMarkdown(context.Background(), withScript)
	if err != nil {
		t.Fatalf("unexpected error with script: %v", err)
	}
	if !strings.Contains(got, "# Title") || !strings.Contains(got, "Body") || strings.Contains(got, "var x=1") {
		t.Fatalf("unexpected markdown output: %q", got)
	}
}

func TestWebExtractConcurrentCooldownAndRecovery(t *testing.T) {
	tool, _ := newStubExtractTool(t, func() (*http.Response, error) {
		return stubResponse(http.StatusOK, testExtractorBody), nil
	}, stubOK())

	var calls atomic.Int32
	var healthy atomic.Bool
	tool.reader = &http.Client{Transport: webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if !healthy.Load() {
			r := stubResponse(http.StatusServiceUnavailable, "down")
			r.Header.Set("Retry-After", "60")
			return r, nil
		}
		return stubReaderHTML(`<html><body><main><p>recovered</p></main></body></html>`, testTargetURL), nil
	})}

	// Fire concurrent requests while reader is down; cooldown should prevent hammering.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := tool.Execute(context.Background(), map[string]any{"url": testTargetURL}); err != nil {
				t.Errorf("fallback execute failed: %v", err)
			}
		}()
	}
	wg.Wait()

	// Expire cooldown manually and verify reader recovers cleanly.
	healthy.Store(true)
	tool.coolMu.Lock()
	tool.coolUntil["reader"] = time.Now().Add(-time.Second)
	tool.coolMu.Unlock()

	got, err := tool.Execute(context.Background(), map[string]any{"url": testTargetURL})
	if err != nil || !strings.Contains(got.Text, "recovered") {
		t.Fatalf("reader did not recover after cooldown expired: %q %v", got.Text, err)
	}
}
