package permission

import (
	"encoding/json"
	"nekocode/tools/core"
	"slices"
	"strings"
	"testing"
)

func domainRequest(domains []string) core.PermissionRequest {
	r := core.PermissionRequest{Scope: "project", Capabilities: []string{core.CapNetOutbound}, Details: map[string]any{}}
	if domains != nil {
		r.Details["outbound_domains"] = domains
	}
	return r
}
func TestDomainGrantsDoNotWiden(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.Allow("shell", domainRequest([]string{"EXAMPLE.COM."})); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		domains []string
		allowed bool
	}{{[]string{"example.com"}, true}, {[]string{}, true}, {[]string{"evil.com"}, false}, {nil, false}} {
		ok := store.Decide("shell", domainRequest(tc.domains)).Allow
		if ok != tc.allowed {
			t.Errorf("%v: allowed=%v", tc.domains, ok)
		}
	}
	if err := store.Allow("shell", domainRequest(nil)); err != nil {
		t.Fatal(err)
	}
	if !store.Decide("shell", domainRequest(nil)).Allow {
		t.Fatal("explicit unrestricted grant lost")
	}
	data, err := json.Marshal(Grant{OutboundDomains: []string{}})
	if err != nil || !strings.Contains(string(data), `"outbound_domains":[]`) {
		t.Fatalf("empty policy lost: %s %v", data, err)
	}
}
func TestPersistedEmptyNetworkGrant(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	if err := store.Allow("shell", domainRequest([]string{})); err != nil {
		t.Fatal(err)
	}
	store = NewStore(root)
	for _, domains := range [][]string{nil, {}, {"example.com"}} {
		got := store.Decide("shell", domainRequest(domains))
		if got.Err != nil || got.Allow != (domains != nil && len(domains) == 0) {
			t.Errorf("empty persisted grant: request %#v, decision %+v", domains, got)
		}
	}
}

func TestScopedDenyMatchesEachRequestedCapability(t *testing.T) {
	g := Grant{Capabilities: []string{core.CapNetOutbound, core.CapFsWritePath},
		OutboundDomains: []string{"example.com"}, WritePaths: []string{t.TempDir()}}
	for _, tc := range []struct {
		domains []string
		path    string
		denied  bool
	}{
		{nil, t.TempDir(), true}, {[]string{}, t.TempDir(), false}, {[]string{"example.com"}, t.TempDir(), true},
		{[]string{"other.com"}, t.TempDir(), false}, {[]string{"other.com"}, g.WritePaths[0], true},
	} {
		request := domainRequest(tc.domains)
		request.Capabilities = append(request.Capabilities, core.CapFsWritePath)
		request.WritePaths = []string{tc.path}
		if got := grantDeniesRequest(g, request); got != tc.denied {
			t.Errorf("domains %#v, path %q: denied %v", tc.domains, tc.path, got)
		}
	}
}

func TestSandboxDomainRulesIntersect(t *testing.T) {
	engine, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell": {OutboundDomains: []string{"example.com", "other.com"}}, "shell(curl *)": {Network: true, OutboundDomains: []string{"EXAMPLE.COM.", "third.com"}},
	}}, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile, ok := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": "curl https://example.com"}, "", ""))
	if !ok || len(profile.OutboundDomains) != 1 || profile.OutboundDomains[0] != "example.com" {
		t.Fatalf("%+v", profile)
	}
	_, err = LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{"shell": {SandboxMode: "host", OutboundDomains: []string{}}}})
	if err == nil {
		t.Fatal("host+restricted allowed")
	}
}

func TestScopedGrantsPersistRealNetworkCapability(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.Allow("shell", domainRequest([]string{"example.com"})); err != nil {
		t.Fatal(err)
	}
	decision := store.Decide("shell", domainRequest([]string{"example.com"}))
	grant, ok := decision.Grant, decision.Allow
	if !ok {
		t.Fatal("scoped grant missing")
	}
	if !slices.Equal(grant.Capabilities, []string{core.CapNetOutbound}) || !slices.Equal(grant.OutboundDomains, []string{"example.com"}) {
		t.Fatal("capability or domain scope changed")
	}
}

func TestSandboxDomainCeilingSurvivesCompoundCommands(t *testing.T) {
	for _, broadDefault := range []bool{false, true} {
		rules := map[string]SandboxProfile{
			"shell(curl *)": {SandboxMode: "read-only", OutboundDomains: []string{"example.com"}},
		}
		if broadDefault {
			rules["shell"] = SandboxProfile{Network: true, SandboxMode: "workspace-write"}
		}
		loaded, err := LoadSandboxRules(PermissionsDecl{Sandbox: rules})
		if err != nil {
			t.Fatal(err)
		}
		engine := NewEngine(DefaultMatchers())
		engine.SetSandboxRules(loaded)
		for _, command := range []string{
			"curl https://evil.example; echo done",
			"echo start && curl https://evil.example",
			"curl https://evil.example || echo failed",
			"curl https://evil.example | cat",
			"curl https://evil.example & echo done",
			"curl https://evil.example\necho done",
		} {
			profile, matched := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": command}, "", ""))
			if !matched || !slices.Equal(profile.OutboundDomains, []string{"example.com"}) {
				t.Errorf("broad default=%v command=%q: domain ceiling lost: %+v matched=%v", broadDefault, command, profile, matched)
			}
			// Only the domain ceiling uses any-subcommand matching. Other
			// sandbox fields still require the original whole-call match.
			if broadDefault && profile.SandboxMode != "workspace-write" || !broadDefault && profile.SandboxMode != "" {
				t.Errorf("broad default=%v command=%q: sandbox mode changed: %+v", broadDefault, command, profile)
			}
		}
	}
}

func TestSandboxCompoundDomainCeilingsIntersect(t *testing.T) {
	for _, domains := range [][]string{{"example.com", "other.com"}, {"other.com"}, {}} {
		engine, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
			"shell":         {Network: true},
			"shell(curl *)": {OutboundDomains: []string{"example.com"}},
			"shell(wget *)": {OutboundDomains: domains},
		}}, nil, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		profile, matched := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": "curl https://example.com; wget https://other.com"}, "", ""))
		want := []string{}
		if slices.Contains(domains, "example.com") {
			want = []string{"example.com"}
		}
		if !matched || profile.OutboundDomains == nil || !slices.Equal(profile.OutboundDomains, want) {
			t.Errorf("wget ceiling=%v: got %+v matched=%v; want non-nil domains=%v", domains, profile, matched, want)
		}
		profile, _ = engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": "echo unrelated"}, "", ""))
		if profile.OutboundDomains != nil {
			t.Errorf("unrelated command inherited a domain ceiling: %+v", profile)
		}
	}
}

func TestSandboxExactCompoundRuleKeepsDomainCeiling(t *testing.T) {
	command := "curl https://example.com; echo done"
	engine, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell(" + command + ")": {Network: true, OutboundDomains: []string{"example.com"}},
	}}, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile, matched := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": command}, "", ""))
	if !matched || !slices.Equal(profile.OutboundDomains, []string{"example.com"}) {
		t.Fatalf("exact compound rule lost domain ceiling: %+v matched=%v", profile, matched)
	}
}

func TestDeniedDomainsPersistedAndEnforcedInGrants(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)

	req := domainRequest([]string{"*.example.com"})
	req.Details["denied_domains"] = []string{"SECRET.Example.com."}
	if err := store.Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	// Reload from disk to confirm JSON round-trip and validation.
	reloaded := NewStore(root)
	if !reloaded.Decide("shell", req).Allow {
		t.Fatal("reloaded grant did not match original request with denied_domains")
	}
	// Same allowlist without denied_domains must NOT be allowed (would widen scope).
	if reloaded.Decide("shell", domainRequest([]string{"*.example.com"})).Allow {
		t.Fatal("grant with denied_domains widened to request without denied_domains")
	}
	// Disjoint subdomain is still allowed.
	if !reloaded.Decide("shell", domainRequest([]string{"api.example.com"})).Allow {
		t.Fatal("grant rejected disjoint allowed subdomain")
	}
	// Requesting the denied domain itself must not be allowed.
	if reloaded.Decide("shell", domainRequest([]string{"secret.example.com"})).Allow {
		t.Fatal("grant allowed denied domain")
	}
	// Stricter denied_domains is allowed.
	stricter := domainRequest([]string{"*.example.com"})
	stricter.Details["denied_domains"] = []string{"secret.example.com", "admin.example.com"}
	if !reloaded.Decide("shell", stricter).Allow {
		t.Fatal("grant rejected stricter denied_domains")
	}

	// Verify GrantsHash changes when a second distinct denied_domains grant is added.
	hash1, err := reloaded.GrantsHash()
	if err != nil || hash1 == "" {
		t.Fatalf("GrantsHash 1 = %q, %v", hash1, err)
	}
	req2 := domainRequest([]string{"*.example.com"})
	req2.Details["denied_domains"] = []string{"other.example.com"}
	if err := reloaded.Allow("shell", req2); err != nil {
		t.Fatal(err)
	}
	hash2, err := reloaded.GrantsHash()
	if err != nil || hash2 == hash1 {
		t.Fatalf("GrantsHash did not change after adding distinct denied_domains grant: %q == %q (%v)", hash1, hash2, err)
	}
}

func TestUpstreamProxyValidationAndInheritance(t *testing.T) {
	if _, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell": {UpstreamProxy: "ftp://bad.example:21"},
	}}); err == nil {
		t.Fatal("expected invalid upstream_proxy to fail validation")
	}

	ws := t.TempDir()
	engine, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell":         {UpstreamProxy: "HTTP://proxy.corp.example:8080/"},
		"shell(npm *)":  {UpstreamProxy: "socks5h://127.0.0.1:1080"},
	}}, nil, ws)
	if err != nil {
		t.Fatal(err)
	}
	// Builtin shell(git pull *) has higher specificity than global shell, but no
	// upstream_proxy, so global upstream_proxy must survive.
	pullProfile, ok := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": "git pull origin main"}, ws, ""))
	if !ok || pullProfile.UpstreamProxy != "http://proxy.corp.example:8080" {
		t.Fatalf("git pull lost global upstream_proxy: %+v (ok=%v)", pullProfile, ok)
	}
	// More specific user rule overrides global upstream_proxy.
	npmProfile, ok := engine.SandboxFor("shell", BuildCallInfo("shell", map[string]any{"command": "npm install"}, ws, ""))
	if !ok || npmProfile.UpstreamProxy != "socks5h://127.0.0.1:1080" {
		t.Fatalf("npm rule did not override upstream_proxy: %+v (ok=%v)", npmProfile, ok)
	}

	// Verify RulesHash notices denied_domains and upstream_proxy changes.
	engineA, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell": {OutboundDomains: []string{"*.example.com"}, DeniedDomains: []string{"a.example.com"}, UpstreamProxy: "env"},
	}}, nil, ws)
	if err != nil {
		t.Fatal(err)
	}
	engineB, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell": {OutboundDomains: []string{"*.example.com"}, DeniedDomains: []string{"b.example.com"}, UpstreamProxy: "env"},
	}}, nil, ws)
	if err != nil {
		t.Fatal(err)
	}
	engineC, err := NewEngineForWorkspace(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell": {OutboundDomains: []string{"*.example.com"}, DeniedDomains: []string{"a.example.com"}, UpstreamProxy: "http://proxy.corp.example:8080"},
	}}, nil, ws)
	if err != nil {
		t.Fatal(err)
	}
	if engineA.RulesHash(ws, "") == engineB.RulesHash(ws, "") {
		t.Fatal("RulesHash ignored denied_domains change")
	}
	if engineA.RulesHash(ws, "") == engineC.RulesHash(ws, "") {
		t.Fatal("RulesHash ignored upstream_proxy change")
	}
}
