package permission

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/tools/core"
)

func TestMain(m *testing.M) { testutil.RunWithTempHome(m) }

func TestWritePathGrantCoversFilesystemRoot(t *testing.T) {
	child := t.TempDir()
	root := filepath.VolumeName(child) + string(filepath.Separator)
	store := NewStore(t.TempDir())
	request := core.PermissionRequest{
		Scope:        "project",
		Capabilities: []string{core.CapFsWritePath},
		WritePaths:   []string{root},
	}
	if err := store.Allow("shell", request); err != nil {
		t.Fatal(err)
	}
	request.WritePaths = []string{child}
	if !store.Decide("shell", request).Allow {
		t.Fatal("filesystem root grant must cover a child path")
	}
	if ContainsAllWritePaths([]string{child}, []string{child + "-sibling"}) {
		t.Fatal("grant must not cover a sibling with the same prefix")
	}
}

func TestStorePersistsProjectGrant(t *testing.T) {
	store := NewStore(t.TempDir())
	req := core.PermissionRequest{
		Scope:        "project",
		Reason:       "needs network",
		Capabilities: []string{core.CapNetOutbound, core.CapFsWritePath},
	}

	if err := store.Allow("shell", req); err != nil {
		t.Fatalf("AllowProject: %v", err)
	}
	if !store.Decide("shell", req).Allow {
		t.Fatal("expected persisted grant to match")
	}
}

func TestStoreScopesFsWriteGrantToWritePaths(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "cache")
	other := filepath.Join(dir, "other")
	store := NewStore(dir)

	req := core.PermissionRequest{
		Scope:        "project",
		Reason:       "needs writable cache",
		Capabilities: []string{core.CapFsWritePath},
		WritePaths:   []string{allowed},
	}
	if err := store.Allow("shell", req); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !store.Decide("shell", req).Allow {
		t.Fatal("expected grant to match the same write path")
	}
	childReq := core.PermissionRequest{
		Capabilities: []string{core.CapFsWritePath},
		WritePaths:   []string{filepath.Join(allowed, "nested")},
	}
	if !store.Decide("shell", childReq).Allow {
		t.Fatal("expected grant to cover descendants of the authorized write path")
	}
	otherReq := core.PermissionRequest{
		Capabilities: []string{core.CapFsWritePath},
		WritePaths:   []string{other},
	}
	if store.Decide("shell", otherReq).Allow {
		t.Fatal("fs.write.path grant must not match a different write path")
	}
}

func TestStorePersistsHostExecutionGrant(t *testing.T) {
	// Host execution grants are persistable: jev-safe can grant them
	// automatically, so an explicit user "always allow" must be remembered
	// with the same durability. Deny rules still override any grant.
	store := NewStore(t.TempDir())
	req := core.PermissionRequest{
		Scope:        "project",
		Capabilities: []string{core.CapProcessHost},
	}
	if err := store.Allow("shell", req); err != nil {
		t.Fatalf("AllowProject: %v", err)
	}
	if !store.Decide("shell", req).Allow {
		t.Fatal("process.host grant was not persisted — explicit user choices must outlive the prompt")
	}
}

func TestStoreDenyTakesPrecedence(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	req := core.PermissionRequest{
		Capabilities: []string{core.CapNetOutbound},
	}
	f := permissionFile{
		Version: permissionStoreVersion,
		Projects: map[string]permissionProject{
			dir: {
				Grants: []Grant{
					{
						Effect:       "deny",
						Tool:         "shell",
						Capabilities: []string{core.CapNetOutbound},
						Workspace:    dir,
					},
					{
						Effect:       "allow",
						Tool:         "shell",
						Capabilities: []string{core.CapNetOutbound, core.CapFsWritePath},
						Workspace:    dir,
					},
				},
			},
		},
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), data, 0o600); err != nil {
		t.Fatal(err)
	}

	if !store.Decide("shell", req).Deny {
		t.Fatal("expected deny to match")
	}
	if store.Decide("shell", req).Allow {
		t.Fatal("allow must not match when deny also matches")
	}
}

func TestRememberRuleRejectsEmptySpecifier(t *testing.T) {
	store := NewStore(t.TempDir())
	err := store.RememberRule(Rule{Tool: "shell", Effect: EffectAllow})
	if err == nil {
		t.Fatal("empty remembered specifier should be rejected")
	}
	if got, err := store.RememberedRules(); err != nil || len(got) != 0 {
		t.Fatalf("empty remembered rule should not persist, got %+v", got)
	}
}

func TestRememberRuleCanonicalizesDuplicates(t *testing.T) {
	store := NewStore(t.TempDir())
	rules := []Rule{
		{Tool: "Shell", Specifier: "  echo hi  ", Effect: EffectAllow},
		{Tool: "shell", Specifier: "echo hi", Effect: EffectAllow},
	}
	for _, r := range rules {
		if err := store.RememberRule(r); err != nil {
			t.Fatalf("RememberRule: %v", err)
		}
	}
	got, err := store.RememberedRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected one canonical remembered rule, got %+v", got)
	}
	if got[0].Tool != "shell" || got[0].Specifier != "echo hi" {
		t.Fatalf("unexpected canonical rule: %+v", got[0])
	}
}

func TestRememberRuleRejectsAutoBroadenedBashSpecifier(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.RememberRule(Rule{Tool: "shell", Specifier: "echo *", Effect: EffectAllow}); err != nil {
		t.Fatalf("command-scoped wildcard should be allowed: %v", err)
	}
	bad := []string{`echo "喵~ *`, "rm -rf *", "npm run:*"}
	for _, spec := range bad {
		if err := store.RememberRule(Rule{Tool: "shell", Specifier: spec, Effect: EffectAllow}); err == nil {
			t.Fatalf("expected remembered bash spec %q to be rejected", spec)
		}
	}
}

// Exact-statement grants are session-scoped now; the store must never accept
// them, because entries are append-only and would outlive the call they match.
func TestRememberRuleRejectsExactBashLiteral(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	literal := `bash -c "$(cat task.txt)"`
	if err := store.RememberRule(Rule{Tool: "shell", Literal: literal, Effect: EffectAllow, Lifetime: LifetimeSession}); err == nil {
		t.Fatal("persisted session-only rule")
	}
	if rules, err := store.RememberedRules(); err != nil || len(rules) != 0 {
		t.Fatalf("session literal reached the file: %+v", rules)
	}
}

func TestStoreRejectsInvalidContractsWithoutRewriting(t *testing.T) {
	store := NewStore(t.TempDir())
	root := store.root
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0700); err != nil {
		t.Fatal(err)
	}
	grant := fmt.Sprintf(`{"workspace":%q,"tool":"shell","effect":"allow","capabilities":["net.outbound"]`, root)
	for _, test := range []struct{ name, fields string }{
		{"invalid role launch", `"role_mcp_launches":["bad"]`},
		{"missing domains", `"capability_grants":[` + grant + `}]`},
		{"duplicate domains", `"capability_grants":[` + grant + `,"outbound_domains":[],"OUTBOUND_DOMAINS":null}]`},
		{"invalid domain", `"capability_grants":[` + grant + `,"outbound_domains":["*"]}]`},
		{"denied_domains on deny grant", fmt.Sprintf(`"capability_grants":[{"workspace":%q,"tool":"shell","effect":"deny","capabilities":["net.outbound"],"outbound_domains":null,"denied_domains":["a.example.com"]}]`, root)},
		{"denied_domains without net.outbound", fmt.Sprintf(`"capability_grants":[{"workspace":%q,"tool":"shell","effect":"allow","capabilities":["process.host"],"outbound_domains":null,"denied_domains":["a.example.com"]}]`, root)},
		{"obsolete grant field", `"grants":[]`},
		{"missing workspace", `"capability_grants":[{"tool":"shell","effect":"allow","capabilities":["net.outbound"],"outbound_domains":null}]`},
		{"invalid rule among valid ones", fmt.Sprintf(`"rules":[{"tool":"shell","specifier":"npm *","effect":"allow","source":"remembered","workspace":%q},{"tool":"shell","specifier":"echo *","effect":"allow","source":"remembered","workspace":%q,"lifetime":"session"}]`, root, root)},
		{"unscoped rule", `"rules":[{"tool":"shell","specifier":"npm *","effect":"allow","source":"remembered"}]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := fmt.Sprintf(`{"version":%d,"projects":{%q:{%s}}}`, permissionStoreVersion, root, test.fields)
			if err := os.WriteFile(store.Path(), []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			if got := store.Decide("shell", domainRequest(nil)); got.Err == nil || got.Allow || got.Deny {
				t.Fatalf("malformed store used: %+v", got)
			}
			if _, err := store.RememberedRules(); err == nil {
				t.Fatal("rules reader accepted malformed store")
			}
			if err := store.Allow("shell", domainRequest(nil)); err == nil {
				t.Fatal("replaced malformed store")
			}
			after, err := os.ReadFile(store.Path())
			if err != nil || string(after) != before {
				t.Fatal("modified malformed store", err)
			}
		})
	}
}

func TestStoreConcurrentRemembersDoNotLoseRules(t *testing.T) {
	dir := t.TempDir()
	const n = 32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		// Each executor owns a separate Store instance bound to the same file;
		// parallel sub-agents can therefore remember rules concurrently.
		store := NewStore(dir)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rule := Rule{
				Tool:      "read",
				Specifier: fmt.Sprintf("file-%d.txt", idx),
				Effect:    EffectAllow,
			}
			if err := store.RememberRule(rule); err != nil {
				t.Errorf("RememberRule(%d): %v", idx, err)
			}
		}(i)
	}
	wg.Wait()

	rules, err := NewStore(dir).RememberedRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != n {
		t.Fatalf("expected %d remembered rules, got %d", n, len(rules))
	}
}

func TestDuplicateRememberSkipsSave(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	rule := Rule{Tool: "read", Specifier: "a.txt", Effect: EffectAllow}
	if err := store.RememberRule(rule); err != nil {
		t.Fatalf("first RememberRule: %v", err)
	}
	path := store.Path()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if err := store.RememberRule(rule); err != nil {
		t.Fatalf("duplicate RememberRule: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("duplicate remember rewrote the permissions file; expected save to be skipped")
	}
}
