package retention

import (
	"os"
	"testing"
)

func TestRetention(t *testing.T) {
	if err := os.WriteFile(t.TempDir()+"/probe", []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", "new-73"} {
		var h History
		h.Observe("original-28", false)
		h.Observe(s, true)
		t.Logf("input=%q result=%q", s, h.Result())
	}
}
