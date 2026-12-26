package web

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
)

func makeRealisticHTML(sections int) []byte {
	var sb strings.Builder
	sb.WriteString("<!doctype html><html><head><title>API Docs</title><style>body{margin:0}</style></head><body>")
	sb.WriteString("<header><nav><a href=\"/home\">Home</a><a href=\"/docs\">Docs</a></nav></header><main><article>")
	for i := 0; i < sections; i++ {
		fmt.Fprintf(&sb, "<h2>Section %d: Distributed Caching and Indexing</h2>", i)
		fmt.Fprintf(&sb, "<p>This section explains cache invalidation, WAL checkpoints, and <a href=\"/docs/sec-%d\">related reference %d</a> in detail.</p>", i, i)
		fmt.Fprintf(&sb, "<pre><code>func Sync%d(ctx context.Context) error {\n\treturn commit(ctx, %d)\n}</code></pre>", i, i)
		fmt.Fprintf(&sb, "<ul><li>Item A for section %d</li><li>Item B with <strong>important</strong> notes</li></ul>", i)
	}
	sb.WriteString("</article></main><footer>Copyright</footer></body></html>")
	return []byte(sb.String())
}

func BenchmarkRealWebPageMarkdownAndFilter(b *testing.B) {
	rawHTML := makeRealisticHTML(400)
	base, _ := url.Parse("https://example.com/docs/overview")
	ctx := context.Background()

	b.Run("PageMarkdown", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			out, err := pageMarkdown(ctx, rawHTML, base)
			if err != nil || out == "" {
				b.Fatalf("pageMarkdown failed: %v", err)
			}
		}
	})

	md, err := pageMarkdown(ctx, rawHTML, base)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("FinalizeWith5Keywords", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			out := finalizeContentWithLimit(md, "nonexistent1 nonexistent2 nonexistent3 checkpoints invalidation", maxFetchRunes)
			if out == "" {
				b.Fatal("empty result")
			}
		}
	})

	ip := net.ParseIP("93.184.216.34")
	b.Run("IsPrivateIP", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if isPrivateIP(ip) {
				b.Fatal("unexpected private")
			}
		}
	})
}
