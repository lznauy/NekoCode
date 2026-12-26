package secrets

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestRedactStreamingAndConcurrencyEdgeCases(t *testing.T) {
	secA := "edge-sec-alpha-11111"
	secB := "[REDACTED_CREDENTIAL]_extended_secret"
	secMulti := "edge-multi-line-1\r\nedge-multi-line-2"
	Register(secA, secB, secMulti)

	payload := strings.Join([]string{
		"prefix " + secA + " middle",
		"existing " + Replacement + " stays intact",
		"longer " + secB + " must redact",
		"multiline " + strings.ReplaceAll(secMulti, "\r\n", "\n") + " end",
		"unicode 中文 " + secA + " 🚀",
	}, "\n")

	wantPlain := Redact(payload)
	if strings.Contains(wantPlain, secA) || strings.Contains(wantPlain, secB) {
		t.Fatalf("plain redact leaked secret: %q", wantPlain)
	}
	if !strings.Contains(wantPlain, "existing "+Replacement+" stays intact") {
		t.Fatalf("existing Replacement marker was corrupted: %q", wantPlain)
	}

	// Streaming filter across chunk sizes 1, 2, 3, 7, 19 must match one-shot Redact.
	raw := []byte(payload)
	for _, chunkSize := range []int{1, 2, 3, 7, 19, len(raw)} {
		f := NewFilter()
		var out bytes.Buffer
		for i := 0; i < len(raw); i += chunkSize {
			end := min(i+chunkSize, len(raw))
			out.Write(f.Transform(raw[i:end], false))
		}
		out.Write(f.Transform(nil, true))
		if out.String() != wantPlain {
			t.Fatalf("chunkSize=%d mismatch:\ngot:  %q\nwant: %q", chunkSize, out.String(), wantPlain)
		}
	}

	// RedactPreservingLines must keep exact newline count for normalized CRLF secrets.
	preserved := RedactPreservingLines(payload)
	if strings.Contains(preserved, "edge-multi-line-1") || strings.Contains(preserved, "edge-multi-line-2") {
		t.Fatalf("multiline secret leaked: %q", preserved)
	}
	if strings.Count(preserved, "\n") != strings.Count(payload, "\n") {
		t.Fatalf("line count changed: got %d, want %d", strings.Count(preserved, "\n"), strings.Count(payload, "\n"))
	}

	// Concurrent Register + Redact + RedactPreservingLines + Filter under -race.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				if i%10 == 0 {
					Register(fmt.Sprintf("concurrent-secret-%d-%d", id, i))
				}
				_ = Redact(payload)
				_ = RedactPreservingLines(payload)
				f := NewFilter()
				_ = f.Transform(raw[:len(raw)/2], false)
				_ = f.Transform(raw[len(raw)/2:], true)
			}
		}(g)
	}
	wg.Wait()
}
