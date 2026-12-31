package calllog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/extension/roles"
	utilhttp "nekocode/internal/httpx"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestCallRecordsCorrelateRetriesWithoutLeakingRequestData(t *testing.T) {
	identity := protocol.ExecutionIdentity{RunID: "run", TaskID: "task", AttemptID: "attempt"}
	ctx := protocol.WithExecutionIdentity(t.Context(), identity)
	first := NewRecord(ctx, "subagent", "session", time.Now())
	second := NewRecord(ctx, "compaction", "session", time.Now())
	if first.Execution != identity || second.Execution != identity || first.CallID == "" || first.CallID == second.CallID {
		t.Fatalf("physical calls lost execution scope: %+v / %+v", first, second)
	}
	meta := &types.RequestMeta{Model: "model", Protocol: "openai", BaseURL: "https://user:SECRET@example.com/v1/SECRET?key=SECRET", EffectiveEffort: "high"}
	second.SetOutcome(types.StreamUsage{PromptTokens: 10, CompletionTokens: 2, SystemFingerprint: "SECRET"}, meta, errors.New("body: SECRET"))
	data, err := json.Marshal(second)
	if err != nil || strings.Contains(string(data), "SECRET") || second.BaseURL != "https://example.com" || second.TotalTokens != 12 || second.EffectiveEffort != "high" || second.SystemFingerprint == "" {
		t.Fatalf("unsafe or incomplete call outcome: %s, %v", data, err)
	}
	unbound := NewRecord(context.Background(), "", "", time.Now())
	if unbound.Execution != (protocol.ExecutionIdentity{}) || unbound.Source != "unknown" {
		t.Fatalf("call logging invented an execution owner: %+v", unbound)
	}
}

func TestRecordSetUsage(t *testing.T) {
	var rec Record
	rec.SetUsage(types.StreamUsage{PromptTokens: 21_865, CacheHitTokens: 21_200, CompletionTokens: 732, ReasoningTokens: 283, CacheUsageReported: true})
	if rec.TotalTokens != 22_597 || rec.InTokens != 21_865 || rec.CachedTokens != 21_200 || rec.NewTokens != 665 || rec.OutTokens != 732 || rec.ReasoningTokens != 283 {
		t.Fatalf("normalized usage = %+v", rec)
	}
	if rec.CacheHitRatio == nil || *rec.CacheHitRatio < 0.96 || rec.Usage != "22.6k tok · in 21.9k · cached 21.2k · new 665 · out 732 · reasoning 283" {
		t.Fatalf("usage analysis = %+v", rec)
	}
	var unknown Record
	unknown.SetUsage(types.StreamUsage{PromptTokens: 100, CompletionTokens: 10})
	if unknown.CacheUsageReported || unknown.CacheHitRatio != nil || unknown.Usage != "110 tok · in 100 · cached ? · new ? · out 10" {
		t.Fatalf("unknown cache usage = %+v", unknown)
	}
}

func TestPrivacySafeDiagnostics(t *testing.T) {
	if got := FingerprintID("fp-cluster-secret"); got == "" || strings.Contains(got, "secret") {
		t.Fatalf("fingerprint id leaked raw value: %q", got)
	}
	err := utilhttp.NewHTTPError(400, `{"error":"prompt contained sk-secret"}`)
	if got := ErrorSummary(err); got != "API error (HTTP 400)" {
		t.Fatalf("HTTP error summary = %q", got)
	}
	if got := ErrorSummary(context.Canceled); got != "context canceled" {
		t.Fatalf("cancellation summary = %q", got)
	}
	if got := ErrorSummary(errors.New("user prompt secret")); got != "error: *errors.errorString" {
		t.Fatalf("generic error summary = %q", got)
	}
	if got := SafeBaseURL("https://user:secret@example.com/v1/secret?api_key=secret#token"); got != "https://example.com" {
		t.Fatalf("safe base URL = %q", got)
	}
}

func TestSinkWriteAppendsJSONL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	s := &sink{path: path}

	s.write(Record{Source: "main", Model: "m1", NewTokens: 10})
	s.write(Record{Source: "subagent", Err: "boom"})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2", len(lines))
	}
	var first, second Record
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 1 not JSON: %v", err)
	}
	if first.Source != "main" || first.Model != "m1" || first.NewTokens != 10 {
		t.Errorf("record 1 = %+v", first)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line 2 not JSON: %v", err)
	}
	if second.Err != "boom" {
		t.Errorf("record 2 = %+v", second)
	}
}

func TestShortDigest(t *testing.T) {
	if got := ShortDigest([32]byte{0xab, 0xcd, 0xef, 1, 2, 3}); got != "abcdef010203" {
		t.Fatalf("ShortDigest = %q", got)
	}
}

// captureWrite redirects the package sink and registers cleanup so a test can
// assert on real Write output without touching the user's log directory.
func captureWrite(t *testing.T) *sink {
	t.Helper()
	s := &sink{path: filepath.Join(t.TempDir(), "calls.jsonl")}
	original := defaultSink
	defaultSink = s
	t.Cleanup(func() {
		defaultSink = original
	})
	return s
}

func readRecords(t *testing.T, path string) []Record {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	var records []Record
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d not JSON: %v", i+1, err)
		}
		records = append(records, rec)
	}
	return records
}

func TestWriteKeepsExplicitSessionID(t *testing.T) {
	s := captureWrite(t)

	Write(Record{Source: "main", SessionID: "explicit"})

	records := readRecords(t, s.path)
	if len(records) != 1 || records[0].SessionID != "explicit" {
		t.Fatalf("records = %+v", records)
	}
}

func TestWriteOmitsSessionWithoutProvider(t *testing.T) {
	s := captureWrite(t)

	Write(Record{Source: "main"})

	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(data), `"session"`) {
		t.Fatalf("record should omit session when no provider is registered: %s", data)
	}
}

func TestNewRecordSnapshotsPolicyConfiguration(t *testing.T) {
	configuration := protocol.PolicyConfiguration{Schema: 1, Hash: "policy-hash", Revision: 3, Incomplete: true}
	ctx := protocol.WithPolicyConfiguration(t.Context(), configuration)
	record := NewRecord(ctx, "main", "session", time.Now())
	if record.Policy != configuration {
		t.Fatal("policy configuration omitted from record")
	}
	if NewRecord(t.Context(), "main", "session", time.Now()).Policy != (protocol.PolicyConfiguration{}) {
		t.Fatal("policy configuration leaked across requests")
	}
}

func TestProfileDiagnosticUsesOwnerHashOnly(t *testing.T) {
	profile := roles.Profile{Name: "profile-secret-sentinel", Tools: []string{"read"}}
	hash := profile.ConfigurationHash()
	record := NewRecord(protocol.WithProfileConfiguration(t.Context(), hash), "subagent", "session", time.Now())
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if record.ProfileHash != hash || strings.Contains(string(data), "profile-secret-sentinel") {
		t.Fatal("missing profile hash or leaked declaration")
	}
	if NewRecord(t.Context(), "main", "session", time.Now()).ProfileHash != "" {
		t.Fatal("profile leaked into unrelated call")
	}
}

func TestNewRecordCarriesAccessObservation(t *testing.T) {
	sample := protocol.AccessObservation{Schema: 1, Mode: "auto", RulesHash: "v1:rules", WorkspaceHash: "v1:workspace", StoreUnavailable: true}
	ctx := protocol.WithAccessObservation(t.Context(), sample)
	record := NewRecord(ctx, "main", "session", time.Now())
	sample.Mode = "full"
	if record.Access.Mode != "auto" || record.Access != protocol.AccessObservationFromContext(ctx) {
		t.Fatalf("lost request sample: %+v", record.Access)
	}
	if NewRecord(t.Context(), "main", "session", time.Now()).Access != (protocol.AccessObservation{}) {
		t.Fatal("invented access observation")
	}
}

type sampleCategorizedErr struct {
	msg string
	cat string
}

func (e *sampleCategorizedErr) Error() string         { return e.msg }
func (e *sampleCategorizedErr) ErrorCategory() string { return e.cat }

func TestErrorSummaryClassifiesHarnessErrorsSafely(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"output token limit", fmt.Errorf("%w (max_tokens=32768, secret=sk-123)", protocol.ErrOutputTokenLimit), "output token limit reached"},
		{"incomplete response", fmt.Errorf("%w: truncated stream", protocol.ErrIncompleteResponse), "incomplete model response"},
		{"token budget", fmt.Errorf("request denied: %w", modelbudget.ErrTokenLimit), "token budget limit reached"},
		{"call budget", fmt.Errorf("request denied: %w", modelbudget.ErrExhausted), "call budget exhausted"},
		{"unexpected eof", fmt.Errorf("stream: %w", io.ErrUnexpectedEOF), "stream ended unexpectedly"},
		{"categorized error", fmt.Errorf("wrapped: %w", &sampleCategorizedErr{msg: "secret body", cat: "invalid tool call arguments"}), "invalid tool call arguments"},
		{"unknown plain error", errors.New("contains secret prompt"), "error: *errors.errorString"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ErrorSummary(tc.err)
			if got != tc.want {
				t.Fatalf("ErrorSummary(%v) = %q, want %q", tc.err, got, tc.want)
			}
			if strings.Contains(got, "secret") || strings.Contains(got, "sk-123") {
				t.Fatalf("ErrorSummary leaked sensitive text: %q", got)
			}
		})
	}
}

func TestDefaultSinkFollowsHomeEnvChanges(t *testing.T) {
	homeA := t.TempDir()
	homeB := t.TempDir()
	t.Setenv("HOME", homeA)
	Write(Record{Source: "test-a", SessionID: "sess-a"})
	logA := filepath.Join(homeA, ".nekocode", "logs", logFileName)
	dataA, err := os.ReadFile(logA)
	if err != nil || !strings.Contains(string(dataA), `"sess-a"`) {
		t.Fatalf("home A calllog = %q, err=%v", dataA, err)
	}

	t.Setenv("HOME", homeB)
	Write(Record{Source: "test-b", SessionID: "sess-b"})
	logB := filepath.Join(homeB, ".nekocode", "logs", logFileName)
	dataB, err := os.ReadFile(logB)
	if err != nil || !strings.Contains(string(dataB), `"sess-b"`) {
		t.Fatalf("home B calllog = %q, err=%v", dataB, err)
	}
	dataAAfter, err := os.ReadFile(logA)
	if err != nil || strings.Contains(string(dataAAfter), `"sess-b"`) {
		t.Fatalf("home B calllog leaked into home A: %q", dataAAfter)
	}
}
