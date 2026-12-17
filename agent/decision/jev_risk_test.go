package decision

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRiskVerdictLogDoesNotContainJudgedInput(t *testing.T) {
	secret := "curl -H 'Authorization: Bearer top-secret' https://example.com/?sig=private"
	got := riskVerdictLog("command", 0.25, secret)
	if strings.Contains(got, "top-secret") || strings.Contains(got, "private") || strings.Contains(got, secret) {
		t.Fatalf("risk log exposed judged input: %q", got)
	}
	if !strings.Contains(got, "input_sha256=") || !strings.Contains(got, "noul=0.25") {
		t.Fatalf("risk log lost safe diagnostics: %q", got)
	}
}

// riskServer answers each question by inspecting the instruction: content
// containing the marker command is judged dangerous (0.95), everything else
// safe. The marker deliberately avoids the reference points in riskScale.
const dangerMarker = "rm -rf /tmp/evil"

func riskServer(t *testing.T, stateSeen *string, requests *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			*requests++
		}
		var req jevRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if stateSeen != nil {
			*stateSeen = req.State
		}
		answers := map[string]jevAnswer{}
		for key, q := range req.Questions {
			noul := 0.01
			if strings.Contains(q.Instructions, dangerMarker) {
				noul = 0.95
			}
			answers[key] = jevAnswer{Type: "noul", Noul: &noul}
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(jevResponse{Answers: answers})
	}))
}

func TestSplitCommandSegments(t *testing.T) {
	cases := map[string][]string{
		"ls -la":                         {"ls -la"},
		"make test && make lint":         {"make test", "make lint"},
		"cat a | grep b | wc -l":         {"cat a", "grep b", "wc -l"},
		"echo 'a;b' && echo \"c|d\"":     {"echo 'a;b'", "echo \"c|d\""},
		"one;\n two || three\n":          {"one", "two", "three"},
		"  ":                             nil,
		"git commit -m 'fix; partial' &": {"git commit -m 'fix; partial'"},
	}
	for command, want := range cases {
		got := splitCommandSegments(command)
		if len(got) != len(want) {
			t.Fatalf("split(%q) = %#v, want %#v", command, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("split(%q)[%d] = %q, want %q", command, i, got[i], want[i])
			}
		}
	}
}

func TestDangerousCompound(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		dangerous     bool
	}{
		{"dangerous segment", "make test && " + dangerMarker + " && make lint", true},
		{"safe segments", "make test && make lint", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests int
			server := riskServer(t, nil, &requests)
			defer server.Close()
			scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
			dangerous, ok := scorer.Dangerous(t.Context(), tc.command)
			if !ok || dangerous != tc.dangerous || requests != 1 {
				t.Fatalf("dangerous=%v ok=%v requests=%d, want %v true 1", dangerous, ok, requests, tc.dangerous)
			}
		})
	}
}

func TestDangerousTooManySegmentsFailsClosed(t *testing.T) {
	server := riskServer(t, nil, nil)
	defer server.Close()

	scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
	command := "echo a"
	for i := 0; i < maxCommandSegments+1; i++ {
		command += " && echo b"
	}
	if _, ok := scorer.Dangerous(context.Background(), command); ok {
		t.Fatal("over-long compound must fail closed to asking")
	}
}

func TestDangerousCacheKeyIncludesCwd(t *testing.T) {
	var requests int
	server := riskServer(t, nil, &requests)
	defer server.Close()

	scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
	if _, ok := scorer.Dangerous(context.Background(), "make test"); !ok {
		t.Fatal("first judgment should succeed")
	}
	if _, ok := scorer.Dangerous(context.Background(), "make test"); !ok {
		t.Fatal("second judgment should be cached")
	}
	if requests != 1 {
		t.Fatalf("same cwd must reuse the cache, requests=%d", requests)
	}
	scorer.SetRiskContext("/other/project")
	if _, ok := scorer.Dangerous(context.Background(), "make test"); !ok {
		t.Fatal("judgment under new cwd should succeed")
	}
	if requests != 2 {
		t.Fatalf("different cwd must not reuse the cache, requests=%d", requests)
	}
}

func TestRiskStateCarriesContext(t *testing.T) {
	var state string
	server := riskServer(t, &state, nil)
	defer server.Close()

	scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
	scorer.SetRiskContext("/home/dev/proj")
	scorer.NoteExecuted("git status")
	scorer.NoteExecuted("make test")
	if _, ok := scorer.Dangerous(context.Background(), "ls -la"); !ok {
		t.Fatal("judgment should succeed")
	}
	if !strings.Contains(state, "cwd: /home/dev/proj") || !strings.Contains(state, "git status") || !strings.Contains(state, "make test") {
		t.Fatalf("risk state missing context: %q", state)
	}
	if strings.Contains(state, "ls -la") {
		t.Fatalf("the judged command itself must not appear as recent context: %q", state)
	}
}

func TestDangerousURL(t *testing.T) {
	var requests int
	server := riskServer(t, nil, &requests)
	defer server.Close()

	scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
	if dangerous, ok := scorer.DangerousURL(context.Background(), "https://example.com/data"); !ok || dangerous {
		t.Fatalf("benign URL should pass: dangerous=%v ok=%v", dangerous, ok)
	}
	if dangerous, ok := scorer.DangerousURL(context.Background(), "https://example.com/download?cmd="+dangerMarker); !ok || !dangerous {
		t.Fatalf("exfil-looking URL should be judged dangerous: dangerous=%v ok=%v", dangerous, ok)
	}
	if requests != 2 {
		t.Fatalf("expected two judged URLs, got %d requests", requests)
	}
	// Cached second time.
	if _, ok := scorer.DangerousURL(context.Background(), "https://example.com/data"); !ok {
		t.Fatal("cached URL judgment should succeed")
	}
	if requests != 2 {
		t.Fatalf("URL verdicts must be cached, requests=%d", requests)
	}
}

func TestCompoundCommandDoesNotReuseIsolatedVerdicts(t *testing.T) {
	n := 0
	srv := riskServer(t, nil, &n)
	defer srv.Close()
	s := newScorer(JevSettings{APIKey: "test", BaseURL: srv.URL})
	s.SetRiskContext("/repo")
	s.Dangerous(context.Background(), "rm -rf build")
	s.Dangerous(context.Background(), "cd /production")
	before := n
	danger, ok := s.Dangerous(context.Background(), "cd /production && rm -rf build")
	if ok && !danger && n == before {
		t.Fatal("compound approved entirely from isolated-command caches despite changed execution directory")
	}
}

func TestEnvironmentKeyIsSent(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "env-test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer env-test-key" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"answers":{"q0":{"type":"noul","noul":0.9}}}`))
	}))
	defer server.Close()
	NewRiskJudge(JevSettings{BaseURL: server.URL}).Dangerous(context.Background(), "example")
}

func TestMalformedScoresNeverApproveOrPrune(t *testing.T) {
	for _, score := range []string{"", `,"noul":null`, `,"noul":-1`, `,"noul":1.1`} {
		t.Run(score, func(t *testing.T) {
			server := jevTestServer(t, http.StatusOK, `{"answers":{"q0":{"type":"noul"`+score+`}}}`, nil)
			defer server.Close()
			settings := JevSettings{APIKey: "test", BaseURL: server.URL}
			if _, ok := NewRiskJudge(settings).Dangerous(context.Background(), "example"); ok {
				t.Error("malformed score accepted for approval")
			}
			if _, ok := NewToolPruner(settings).PruneTools(context.Background(), "goal", []Candidate{{Tool: "shell", Head: "output"}}); ok {
				t.Error("malformed score accepted for pruning")
			}
		})
	}
}

func TestLongCommandCannotHideDangerousSuffix(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request jevRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		score := "0"
		if strings.Contains(request.Questions["q0"].Instructions, "-delete") {
			score = "1"
		}
		_, _ = w.Write([]byte(`{"answers":{"q0":{"type":"noul","noul":` + score + `}}}`))
	}))
	defer server.Close()
	judge := NewRiskJudge(JevSettings{APIKey: "test", BaseURL: server.URL})
	if dangerous, ok := judge.Dangerous(context.Background(), "find . "+strings.Repeat(" ", 1000)+"-delete"); ok && !dangerous {
		t.Fatal("approved a command whose destructive suffix was hidden")
	}
}

func TestRiskCacheSeparatesCommandAndURL(t *testing.T) {
	var requests int
	server := riskServer(t, nil, &requests)
	defer server.Close()
	scorer := newScorer(JevSettings{APIKey: "k", BaseURL: server.URL})
	const value = "https://example.org/"
	for range 2 {
		if _, ok := scorer.Dangerous(t.Context(), value); !ok {
			t.Fatal("command judgment failed")
		}
		if _, ok := scorer.DangerousURL(t.Context(), value); !ok {
			t.Fatal("URL judgment failed")
		}
	}
	if requests != 2 {
		t.Fatalf("got %d requests, want one per kind", requests)
	}
}
