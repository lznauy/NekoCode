package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStructuredSearchFiltersDeduplicatesAndAuthenticates(t *testing.T) {
	t.Setenv("EXA_API_KEY", "test-exa")
	t.Setenv("TAVILY_API_KEY", "test-tavily")
	for _, provider := range []string{"exa", "tavily"} {
		tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			var args map[string]any
			if err := json.NewDecoder(req.Body).Decode(&args); err != nil {
				t.Fatal(err)
			}
			if provider == "exa" {
				if req.Header.Get("X-Api-Key") != "test-exa" || args["includeDomains"] == nil || args["contents"] == nil {
					t.Fatal("Exa request contract missing")
				}
			} else if req.Header.Get("Authorization") != "Bearer test-tavily" || args["include_domains"] == nil || args["search_depth"] != "basic" || args["include_answer"] != false {
				t.Fatal("Tavily request contract missing")
			}
			return stubResponse(200, `{"results":[{"title":"Official","url":"https://docs.example.com/guide?utm_source=a#first","highlights":["verified excerpt"],"content":"verified excerpt"},{"url":"https://docs.example.com/guide#second"},{"url":"https://docs.example.com.evil.test/"},{"url":"javascript:alert(1)"},{"url":"https://user:secret@example.com/"}]}`), nil
		})}}
		got, err := tool.Execute(context.Background(), map[string]any{"query": "guide", "provider": provider, "domains": []any{"EXAMPLE.COM"}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(got.Text, "https://docs.example.com/guide") != 1 || !strings.Contains(got.Text, "verified excerpt") || strings.Contains(got.Text, "evil.test") || strings.Contains(got.Text, "javascript:") || strings.Contains(got.Text, "secret") {
			t.Fatalf("bad sources: %s", got.Text)
		}
	}
}

func TestSearchFailoverCooldownAndExplicitProvider(t *testing.T) {
	t.Setenv("EXA_API_KEY", "test-exa")
	t.Setenv("TAVILY_API_KEY", "test-tavily")
	exaCalls, tavilyCalls := 0, 0
	tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "api.exa.ai" {
			exaCalls++
			r := stubResponse(429, "rate limited")
			r.Header.Set("Retry-After", "120")
			return r, nil
		}
		tavilyCalls++
		return stubResponse(200, `{"results":[{"title":"Backup","url":"https://example.com/source","content":"source excerpt"}]}`), nil
	})}}
	for range 2 {
		got, err := tool.Execute(context.Background(), map[string]any{"query": "source"})
		if err != nil || !strings.Contains(got.Text, "switched") || !strings.Contains(got.Text, "tavily") {
			t.Fatalf("no fallback disclosure: %q %v", got.Text, err)
		}
	}
	if exaCalls != 1 || tavilyCalls != 2 {
		t.Fatalf("cooldown ignored: exa=%d tavily=%d", exaCalls, tavilyCalls)
	}
	if _, err := tool.Execute(context.Background(), map[string]any{"query": "source", "provider": "exa"}); err == nil || tavilyCalls != 2 {
		t.Fatal("explicit provider must not switch")
	}
}

func TestSearchNeverDropsFiltersOrFailsOverAfterCancellation(t *testing.T) {
	t.Setenv("EXA_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")
	tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("unconfigured filtered search reached network")
		return nil, nil
	})}}
	if _, err := tool.Execute(context.Background(), map[string]any{"query": "source", "domains": []string{"example.com"}}); err == nil || !strings.Contains(err.Error(), "never silently removed") {
		t.Fatalf("filters dropped: %v", err)
	}
	t.Setenv("EXA_API_KEY", "test-exa")
	t.Setenv("TAVILY_API_KEY", "test-tavily")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	tool.client.Transport = webRoundTripFunc(func(*http.Request) (*http.Response, error) { calls++; cancel(); return nil, ctx.Err() })
	if _, err := tool.Execute(ctx, map[string]any{"query": "source"}); err == nil || calls != 1 {
		t.Fatalf("cancellation retried: calls=%d err=%v", calls, err)
	}
}

func TestSearchPreservesLongUnfilteredProviderResponse(t *testing.T) {
	t.Setenv("EXA_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")
	body, _ := json.Marshal(map[string]any{"result": map[string]any{"content": []map[string]string{{"text": strings.Repeat("head ", 4000) + "exact omitted tail"}}}})
	tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(*http.Request) (*http.Response, error) {
		r := stubResponse(200, string(body))
		r.Header.Set("Content-Type", "application/json")
		return r, nil
	})}}
	got, err := tool.Execute(context.Background(), map[string]any{"query": "source"})
	if err != nil || got.Artifact.Path == "" {
		t.Fatalf("source not preserved: %+v %v", got, err)
	}
	full, err := os.ReadFile(got.Artifact.Path)
	if err != nil || !strings.HasSuffix(string(full), "exact omitted tail") {
		t.Fatal("parser discarded tail before storage")
	}
}

func TestSearchCooldownRetryAfter(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"0": 0, time.Unix(0, 0).UTC().Format(http.TimeFormat): 0,
		"120": 2 * time.Minute, "7200": 10 * time.Minute, "": time.Minute,
		"2m": time.Minute, "0.5": time.Minute, "99999999999": 10 * time.Minute,
		"999999999999999999999999": 10 * time.Minute, "  15  ": 15 * time.Second,
	} {
		if got := searchCooldown(raw); got != want {
			t.Errorf("Retry-After %q: got %v, want %v", raw, got, want)
		}
	}
}
func TestOverlappingSearchCooldownsKeepLaterDeadline(t *testing.T) {
	tool := &WebSearchTool{}
	tool.coolSearchProvider("exa", 5*time.Minute)
	deadline := tool.coolUntil["exa"]
	tool.coolSearchProvider("exa", time.Second)
	if !tool.coolUntil["exa"].Equal(deadline) {
		t.Errorf("shorter cooldown replaced deadline %v with %v", deadline, tool.coolUntil["exa"])
	}
	tool.coolSearchProvider("exa", 8*time.Minute)
	if !tool.coolUntil["exa"].After(deadline) || tool.searchCoolingDown("tavily") {
		t.Fatal("cooldown was not extended independently")
	}
}

func TestSearchExaRetriesOnceOnTransientEOF(t *testing.T) {
	t.Setenv("EXA_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")
	prevDelay := exaEOFRetryDelay
	exaEOFRetryDelay = 0
	t.Cleanup(func() { exaEOFRetryDelay = prevDelay })

	calls := 0
	body, _ := json.Marshal(map[string]any{"result": map[string]any{"content": []map[string]string{{"text": "recovered exa result"}}}})
	tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, io.EOF
		}
		r := stubResponse(200, string(body))
		r.Header.Set("Content-Type", "application/json")
		return r, nil
	})}}

	got, err := tool.Execute(context.Background(), map[string]any{"query": "transient eof"})
	if err != nil {
		t.Fatalf("expected EOF retry to succeed: %v", err)
	}
	if calls != 2 || !strings.Contains(got.Text, "recovered exa result") {
		t.Fatalf("calls=%d text=%q", calls, got.Text)
	}
}

func TestSearchExaMCPRateLimitEngagesCooldown(t *testing.T) {
	t.Setenv("EXA_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")

	exaCalls := 0
	rateLimitBody, _ := json.Marshal(map[string]any{
		"result": map[string]any{
			"isError": true,
			"content": []map[string]string{{"text": "You've hit Exa's free MCP rate limit. Add an EXA_API_KEY."}},
		},
	})
	tool := &WebSearchTool{client: &http.Client{Transport: webRoundTripFunc(func(*http.Request) (*http.Response, error) {
		exaCalls++
		r := stubResponse(200, string(rateLimitBody))
		r.Header.Set("Content-Type", "application/json")
		return r, nil
	})}}

	if _, err := tool.Execute(context.Background(), map[string]any{"query": "first"}); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("expected rate limit error, got %v", err)
	}
	if !tool.searchCoolingDown("exa") {
		t.Fatal("Exa MCP text rate limit did not engage cooldown")
	}
	if _, err := tool.Execute(context.Background(), map[string]any{"query": "second"}); err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("expected immediate cooldown error, got %v", err)
	}
	if exaCalls != 1 {
		t.Fatalf("expected 1 network call while cooling down, got %d", exaCalls)
	}
}
