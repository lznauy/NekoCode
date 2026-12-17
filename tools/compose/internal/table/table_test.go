package table

import (
	"strings"
	"testing"
)

func TestValidatedRecordRowCount(t *testing.T) {
	const header = "id\tname"
	for body, want := range map[string]int{"": 0, "\n": 0, "\r\n": 0, "\n1\tA": 1, "\r\n1\tA\r\n2\tB\r\n": 2} {
		if got, err := Validate(header+body, header); err != nil || got != want {
			t.Errorf("%q: rows=%d err=%v", body, got, err)
		}
	}
	if _, err := Validate(header+"\n1\tA\n2\t", header); err == nil {
		t.Fatal("accepted incomplete row")
	}
}

func BenchmarkOrderColumns(b *testing.B) {
	record := "c\ta\tb" + strings.Repeat("\r\n123\t456\t789", 12000)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := OrderColumns(record, "a\tb\tc"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestOrderColumnsPreservesMixedLineEndings(t *testing.T) {
	const input = "c\ta\tb\r\n3\t1\t2\n六\t四\t五\r\n9\t7\t8"
	const want = "a\tb\tc\r\n1\t2\t3\n四\t五\t六\r\n7\t8\t9"
	got, err := OrderColumns(input, "a\tb\tc")
	if err != nil || got != want {
		t.Fatalf("record=%q err=%v", got, err)
	}
}

func TestOrderColumnsRejectsInvalidRowsAtOriginalPosition(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"3\t \t2", "record line 3 column 2 is empty"},
		{"3\t", "record line 3 must contain 3 tab-separated fields"},
		{"3\t1\t2\t4", "record line 3 must contain 3 tab-separated fields"},
		{"3\t1\x00\t2", "record line 3 must contain 3 tab-separated fields"},
	} {
		got, err := OrderColumns("c\ta\tb\r\n3\t1\t2\n"+tc.line, "a\tb\tc")
		if got != "" || err == nil || err.Error() != tc.want {
			t.Errorf("row %q: output %q, err %v", tc.line, got, err)
		}
	}
}

func BenchmarkValidateTSV(b *testing.B) {
	record := "c\ta\tb" + strings.Repeat("\r\n123\t456\t789", 12000)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Validate(record, "c\ta\tb"); err != nil {
			b.Fatal(err)
		}
	}
}
