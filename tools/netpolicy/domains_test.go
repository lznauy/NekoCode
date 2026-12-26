package netpolicy

import (
	"reflect"
	"testing"
)

func TestDomains(t *testing.T) {
	got, err := Normalize([]string{"EXAMPLE.COM.", "例子.中国", "example.com", "*.API.Example.COM."})
	if err != nil || !reflect.DeepEqual(got, []string{"*.api.example.com", "example.com", "xn--fsqu00a.xn--fiqs8s"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, domain := range []string{"", "*", "*.com", "*.*.example.com", "foo*.example.com", "a.*.example.com", "https://example.com", "example.com:443", "127.0.0.1", "::1", "a..com", "-a.com", "example.com/path", "foo_bar.com"} {
		if _, err := Normalize([]string{domain}); err == nil {
			t.Errorf("accepted invalid pattern %q", domain)
		}
	}
	if _, err := NormalizeHost("*.example.com"); err == nil {
		t.Error("NormalizeHost accepted wildcard")
	}
	if host, err := NormalizeHost("API.Example.com."); err != nil || host != "api.example.com" {
		t.Fatalf("NormalizeHost = %q, %v", host, err)
	}
	for _, raw := range []any{nil, "example.com", []any{123}} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("accepted %+v", raw)
		}
	}
	if got, err := Parse([]any{}); err != nil || got == nil {
		t.Fatal("empty set lost")
	}
	if Intersect([]string{"a.com"}, []string{"b.com"}) == nil {
		t.Fatal("intersection became unrestricted")
	}
	if got := Intersect([]string{"*.example.com"}, []string{"api.example.com", "example.com"}); !reflect.DeepEqual(got, []string{"api.example.com"}) {
		t.Fatalf("wildcard intersect exact = %v", got)
	}
	if got := Intersect([]string{"*.example.com"}, []string{"*.sub.example.com"}); !reflect.DeepEqual(got, []string{"*.sub.example.com"}) {
		t.Fatalf("wildcard intersect narrower wildcard = %v", got)
	}
	if Covers([]string{}, nil) || !Covers(nil, []string{"a.com"}) || Covers([]string{"a.com"}, []string{"b.com"}) {
		t.Fatal("coverage widened")
	}
	if !Covers([]string{"*.example.com"}, []string{"api.example.com", "*.sub.example.com"}) {
		t.Fatal("wildcard should cover subdomains and narrower wildcards")
	}
	if Covers([]string{"*.example.com"}, []string{"example.com"}) {
		t.Fatal("wildcard must not cover bare apex")
	}
	if Covers([]string{"api.example.com"}, []string{"*.example.com"}) {
		t.Fatal("exact domain must not cover wildcard")
	}
	if ok, _ := Allowed("api.example.com", []string{"*.example.com"}, nil); !ok {
		t.Fatal("wildcard should allow subdomain")
	}
	if ok, _ := Allowed("example.com", []string{"*.example.com"}, nil); ok {
		t.Fatal("wildcard must not allow bare apex")
	}
	if ok, deniedBy := Allowed("secret.example.com", []string{"*.example.com"}, []string{"secret.example.com"}); ok || deniedBy != "secret.example.com" {
		t.Fatalf("deny must override allow: ok=%v deniedBy=%q", ok, deniedBy)
	}
	if ok, deniedBy := Allowed("a.secret.example.com", []string{"*.example.com"}, []string{"*.secret.example.com"}); ok || deniedBy != "*.secret.example.com" {
		t.Fatalf("wildcard deny must override broader allow: ok=%v deniedBy=%q", ok, deniedBy)
	}
}

func TestCoversPolicyAndDeniedFromDetails(t *testing.T) {
	// Grant: *.example.com minus secret.example.com
	haveAllow := []string{"*.example.com"}
	haveDeny := []string{"secret.example.com"}

	// Cannot drop denied_domains when requesting *.example.com.
	if CoversPolicy(haveAllow, haveDeny, []string{"*.example.com"}, nil) {
		t.Fatal("CoversPolicy allowed dropping denied_domains")
	}
	// Equal or stricter denied_domains is covered.
	if !CoversPolicy(haveAllow, haveDeny, []string{"*.example.com"}, []string{"secret.example.com", "other.example.com"}) {
		t.Fatal("CoversPolicy rejected equal/stricter denied_domains")
	}
	// Narrower allowlist that doesn't even overlap secret.example.com is covered without repeating deny.
	if !CoversPolicy(haveAllow, haveDeny, []string{"api.example.com"}, nil) {
		t.Fatal("CoversPolicy rejected disjoint subdomain")
	}
	// Requesting the denied domain itself must fail.
	if CoversPolicy(haveAllow, haveDeny, []string{"secret.example.com"}, nil) {
		t.Fatal("CoversPolicy allowed explicitly denied domain")
	}
	// Broad network grant (nil allow) with denied_domains.
	if CoversPolicy(nil, []string{"*.corp.example"}, nil, nil) {
		t.Fatal("CoversPolicy allowed dropping denied_domains on broad network")
	}
	if !CoversPolicy(nil, []string{"*.corp.example"}, nil, []string{"*.corp.example"}) {
		t.Fatal("CoversPolicy rejected matching broad network denied_domains")
	}
	if CoversPolicy(nil, []string{"*.corp.example"}, []string{"*.corp.example"}, []string{"a.corp.example"}) {
		t.Fatal("CoversPolicy allowed narrowing wildcard deny to single subdomain")
	}
	// Broader grant without deny covers narrower request with deny.
	if !CoversPolicy(haveAllow, nil, haveAllow, haveDeny) {
		t.Fatal("CoversPolicy rejected request adding denied_domains")
	}

	got, err := DeniedFromDetails(map[string]any{"denied_domains": []any{"SECRET.Example.com."}})
	if err != nil || !reflect.DeepEqual(got, []string{"secret.example.com"}) {
		t.Fatalf("DeniedFromDetails = %v, %v", got, err)
	}
	if got, err := DeniedFromDetails(map[string]any{}); err != nil || got != nil {
		t.Fatalf("absent DeniedFromDetails = %v, %v", got, err)
	}
}

func TestNormalizeUpstreamProxy(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"ENV", "env"},
		{"env", "env"},
		{"HTTP://proxy.corp.example:8080/", "http://proxy.corp.example:8080"},
		{"https://user:pass@proxy.corp.example:8443", "https://user:pass@proxy.corp.example:8443"},
		{"socks5://127.0.0.1:1080", "socks5://127.0.0.1:1080"},
		{"SOCKS5H://[::1]:1080", "socks5h://[::1]:1080"},
	} {
		got, err := NormalizeUpstreamProxy(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeUpstreamProxy(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{
		"ftp://proxy.example:21",
		"proxy.example:8080",
		"http://",
		"http://proxy.example:",
		"http://[::1]:",
		"http://proxy.example:99999",
		"http://proxy.example:0",
		"http://proxy.example:8080/path",
		"http://proxy.example:8080?x=1",
		"http://proxy.example:8080#frag",
		"socks4://127.0.0.1:1080",
	} {
		if got, err := NormalizeUpstreamProxy(bad); err == nil {
			t.Errorf("NormalizeUpstreamProxy(%q) unexpectedly succeeded: %q", bad, got)
		}
	}
}
