package text

import "testing"

func TestNormalizeTerminalOutput(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"中文输出 🐈\n", "中文输出 🐈\n"},
		{"\x9b31m红\x9b0m", "红"},
		{"a\r\n\x1b[32m绿\x1b[0m\rb", "a\n绿\nb"},
		{"\x1b[31mred\x1b[0m", "red"},
		{"first\r\nsecond", "first\nsecond"},
		{"first\n\rsecond", "first\nsecond"},
		{"working\rdone", "working\ndone"},
	}
	for _, tt := range tests {
		if got := NormalizeTerminalOutput(tt.in); got != tt.want {
			t.Errorf("NormalizeTerminalOutput(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTruncateByRuneMatchesRunePrefix(t *testing.T) {
	for _, s := range []string{"", " abc ", "A字🐈e\u0301", "\xff\xfe中", "字\xff"} {
		for limit := 0; limit <= len(s)+1; limit++ {
			want := s
			if runes := []rune(s); len(runes) > limit {
				want = string(runes[:limit])
			}
			if got := TruncateByRune(s, limit); got != want {
				t.Errorf("TruncateByRune(%q, %d) = %q, want %q", s, limit, got, want)
			}
		}
	}
}
