package toolutil

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func referenceComputeFileHash(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.TrimRight(line, " \t"))
	}
	norm := strings.TrimRight(b.String(), "\n")
	h := fnv.New32a()
	_, _ = h.Write([]byte(norm))
	return fmt.Sprintf("%08X", h.Sum32())
}

func TestComputeFileHashMatchesReferenceRandom(t *testing.T) {
	edgeInputs := []string{
		"",
		"\n",
		"\r",
		"\r\n",
		"\n\n\n",
		"\r\n\r\r\n",
		"   \t \n  \t\r\n ",
		"\nhello",
		"\r\nhello \t",
		"hello\n\nworld\n\n",
		"a\nb\n ",
		"a \t\r\n \t\r\nb\t \r",
		"中文  \t\r\n\r\n🚀\t\n\n",
		"\r\r\n\n\r",
	}
	for _, in := range edgeInputs {
		if got, want := ComputeFileHash(in), referenceComputeFileHash(in); got != want {
			t.Fatalf("ComputeFileHash(%q) = %s, want %s", in, got, want)
		}
	}

	rng := rand.New(rand.NewSource(99))
	tokens := []string{"a", "bc", " ", "\t", "\n", "\r", "\r\n", "中", "\v", "\f"}
	for i := range 500 {
		var sb strings.Builder
		n := rng.Intn(40)
		for range n {
			sb.WriteString(tokens[rng.Intn(len(tokens))])
		}
		in := sb.String()
		if got, want := ComputeFileHash(in), referenceComputeFileHash(in); got != want {
			t.Fatalf("random case %d ComputeFileHash(%q) = %s, want %s", i, in, got, want)
		}
	}
}

func TestStripAnsiMatchesReferenceExhaustive(t *testing.T) {
	// Every single raw byte 0x00..0xFF followed by a CSI-like payload.
	for b := range 256 {
		in := "prefix" + string([]byte{byte(b)}) + "31mred" + string([]byte{byte(b)}) + "0msuffix"
		if got, want := StripAnsi(in), ansi.Strip(in); got != want {
			t.Fatalf("byte 0x%02x: StripAnsi(%q) = %q, want %q", b, in, got, want)
		}
	}
	// Multi-byte UTF-8 boundary cases: C1 UTF-8, overlongs, surrogates, truncated sequences, valid Unicode.
	samples := []string{
		"plain ascii 123 !@#",
		"中文日本語한국어 🚀🔥",
		"\xc2\x80text",
		"\xc2\x9b31mred\xc2\x9b0m",
		"\xc2\x9fend",
		"\xc2\xa0nbsp",
		"\xc0\x9b31mred",
		"\xc1\x9b31mred",
		"\xe0\x9b\x80[31mred",
		"\xed\xa0\x80\x9b31mred", // UTF-16 high surrogate + raw CSI
		"\xf0\x80\x9b\x80[31mred",
		"\xf4\x90\x80\x80\x9b31m",
		"\xe4\xb8", // truncated valid 3-byte UTF-8
		"\xf0\x9f\x9a",
		"\xef\xbf\xbd", // literal U+FFFD
		"\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\",
		"\x1bP1$r0m\x1b\\after-dcs",
	}
	for _, in := range samples {
		if got, want := StripAnsi(in), ansi.Strip(in); got != want {
			t.Fatalf("sample %q: StripAnsi=%q, ansi.Strip=%q", in, got, want)
		}
	}
}
