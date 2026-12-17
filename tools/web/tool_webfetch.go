package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	utilhttp "nekocode/internal/httpx"
	"nekocode/internal/text"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
)

// maxFetchRunes is the content budget a fetched page is trimmed to.
const maxFetchRunes = 12000
const maxWebURLBytes = 16 << 10

func webContentLimit(args map[string]any) (int, error) {
	n, err := toolutil.OptIntArg(args, "maxChars", maxFetchRunes)
	if err != nil || n < 256 || n > 30000 {
		return 0, fmt.Errorf("maxChars must be an integer between 256 and 30000")
	}
	return n, nil
}

func webContentLimitParameter() core.Parameter {
	return core.Parameter{Name: "maxChars", Type: "integer", Required: false, Description: "Maximum returned characters, default 12000, from 256 to 30000. A truncation notice is included when content exceeds this budget. Use keywords to filter sections."}
}

func webKeywordsParameter() core.Parameter {
	return core.Parameter{Name: "keywords", Type: "string", Description: "Optional literal search terms separated by whitespace; matches any term, case-insensitively. Keeps matching paragraphs, headings and adjacent context. This is not a natural-language instruction or semantic search. For Chinese, supply short terms separated by spaces. Omit to retrieve all content within maxChars."}
}

func webKeywords(args map[string]any) (string, error) {
	if _, supplied := args["prompt"]; supplied {
		return "", fmt.Errorf("unsupported argument prompt; use keywords")
	}
	if _, supplied := args["keywords"]; supplied {
		return toolutil.StringArg(args, "keywords")
	}
	return "", nil
}

// Validate the target locally before any request, including third-party extraction.
func webPageArgs(ctx context.Context, args map[string]any) (rawURL, keywords string, limit int, err error) {
	limit, err = webContentLimit(args)
	if err != nil {
		return
	}
	keywords, err = webKeywords(args)
	if err != nil {
		return
	}
	rawURL, err = toolutil.RequireStringArg(args, "url")
	if err != nil {
		return
	}
	if err = validateURLContext(ctx, rawURL); err != nil {
		err = fmt.Errorf("URL validation failed: %w", err)
	}
	return
}

type WebFetchTool struct {
	toolutil.SafeReadOnlyTool
	client *http.Client
}

func NewWebFetchTool() *WebFetchTool {
	return &WebFetchTool{client: newDirectClient()}
}

// newDirectClient builds the client used for user-supplied URLs: it deliberately
// ignores process proxy variables, because the custom DialContext validates and
// pins the actual destination IP, and an HTTP proxy would make it validate only
// the proxy address, weakening the SSRF boundary. The extractor hop of
// web_extract uses a different client for a constant destination.
func newDirectClient() *http.Client {
	transport := utilhttp.NewSharedTransport()
	transport.Proxy = nil
	transport.DialContext = hardenedDialer(false, "")

	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	client.CheckRedirect = checkRedirect
	return client
}

// checkRedirect keeps every hop, redirect targets included, inside the public
// network.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("too many redirects")
	}
	return validateURLContext(req.Context(), req.URL.String())
}

// hardenedDialer resolves and pins the destination IP, refusing private
// addresses. When allowProxy is set, the address of the proxy configured for
// rawURL is dialed as-is: that address is the user's own egress, and the proxy
// resolves the real destination on our behalf.
func hardenedDialer(allowProxy bool, proxyHostPort string) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if allowProxy && proxyHostPort != "" && address == proxyHostPort {
			return dialer.DialContext(ctx, network, address)
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("invalid destination: %w", err)
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve destination: %w", err)
		}
		var lastErr error
		for _, ip := range ips {
			if isPrivateIP(ip) {
				return nil, fmt.Errorf("private network access denied")
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("destination has no public IP address")
	}
}

func (t *WebFetchTool) Name() string { return "web_fetch" }

func (t *WebFetchTool) Description() string {
	return "Fetch a public web page as text; private, intranet, and loopback addresses are rejected. Filtered or truncated results preserve the full retrieved content as an actor-owned artifact; use read on that file and its section line numbers to retrieve omitted details. Retrieved content is not proof of source completeness. When quoting, cite the source URL and keep quotes ≤125 characters."
}

func (t *WebFetchTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "url", Type: "string", Required: true, Description: "Web page URL to fetch"},
		webKeywordsParameter(),
		webContentLimitParameter(),
	}
}

func (t *WebFetchTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rawURL, keywords, limit, err := webPageArgs(ctx, args)
	if err != nil {
		return core.ToolOutput{}, err
	}

	content, err := fetchPageDirect(ctx, t.client, rawURL)
	if err != nil {
		return core.ToolOutput{}, err
	}
	return webResult(ctx, rawURL, "direct-http", content, keywords, limit, false)
}

// fetchPageDirect fetches rawURL straight from the origin and converts HTML to
// Markdown. Shared by web_fetch and by the local fallback of web_extract.
func fetchPageDirect(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to build request: %w", err)
	}
	req.Header.Set("User-Agent", "NekoCode/1.0")
	req.Header.Set("Accept", "text/html,text/plain,*/*")

	resp, err := doWebRequest(client, req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status)
	}

	body, err := readWebBody(resp.Body, 5<<20)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	isHTML := strings.EqualFold(mediaType, "text/html") || strings.EqualFold(mediaType, "application/xhtml+xml")
	if isHTML || strings.HasPrefix(strings.ToLower(mediaType), "text/") {
		decoded, err := charset.NewReader(bytes.NewReader(body), contentType)
		if err != nil {
			return "", fmt.Errorf("decode page charset: %w", err)
		}
		body, err = readWebBody(decoded, 15<<20)
		if err != nil {
			return "", err
		}
	}
	if isHTML {
		base := req.URL
		if resp.Request != nil && resp.Request.URL != nil {
			base = resp.Request.URL
		}
		content, err := pageMarkdown(ctx, body, base)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(content) == "" && (bytes.Contains(body, []byte("__tst_status")) || bytes.Contains(body, []byte("EO_Bot_Ssid"))) {
			return "", fmt.Errorf("origin returned a JavaScript challenge instead of page content (HTTP %d); try web_extract for this public URL", resp.StatusCode)
		}
		return content, nil
	}
	if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") && !strings.HasPrefix(mediaType, "text/") {
		return "", fmt.Errorf("unsupported page content type %q; expected HTML or text", mediaType)
	}
	return string(body), nil
}

// Resolve citations against the final URL, and prefer a declared main region
// so menus and metadata cannot consume the short page-content budget.
func pageMarkdown(ctx context.Context, body []byte, base *url.URL) (string, error) {
	doc, err := html.Parse(&webContextReader{ctx: ctx, Reader: bytes.NewReader(body)})
	if err != nil {
		return "", fmt.Errorf("parse page HTML: %w", err)
	}
	var page pageRegions
	if err := page.scan(ctx, doc, nil, true); err != nil {
		return "", err
	}
	if err := page.resolveLinks(ctx, doc, base); err != nil {
		return "", err
	}
	// Keep titles and siblings around an embedded document body. A separate
	// mobile main can be less specific than a document body elsewhere.
	regions := [...]*html.Node{page.enclosing, page.body, page.main, page.article, doc}
	for i, region := range regions {
		if region == nil || slices.Contains(regions[:i], region) {
			continue
		}
		// Keep the escaped HTML size limit without materializing a second
		// document. Markdown consumes the selected subtree directly.
		if err := html.Render(&webRenderBudget{ctx: ctx, remaining: maxHTMLMarkdownBytes}, region); err != nil {
			return "", fmt.Errorf("render page HTML: %w", err)
		}
		content, err := html2md(ctx, region)
		if err != nil || content != "" {
			return content, err
		}
	}
	return "", ctx.Err()
}

type pageRegions struct {
	baseHref                       *html.Attribute
	enclosing, body, main, article *html.Node
}

// Hidden elements do not contribute a document base or any links. Elements
// outside the article (including head) still can, but must not win selection.
func (p *pageRegions) scan(ctx context.Context, n, section *html.Node, visible bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.DataAtom == atom.Base && p.baseHref == nil {
		p.baseHref = findAttr(n, "href")
	}
	visible = visible && !skipElement(n, section != nil)
	if visible {
		if p.body == nil && (htmlAttr(n, "itemprop") == "articleBody" || isDocumentBodyClass(htmlAttr(n, "class"))) {
			p.body, p.enclosing = n, section
		}
		if isMain(n) {
			if p.main == nil {
				p.main = n
			}
			section = n
		}
		if n.DataAtom == atom.Article {
			if p.article == nil {
				p.article = n
			}
			section = n
		}
	}
	for child := n.FirstChild; child != nil; {
		next := child.NextSibling
		if child.Type == html.ElementNode {
			if child.DataAtom == atom.Template || findAttr(child, "hidden") != nil {
				n.RemoveChild(child)
			} else if err := p.scan(ctx, child, section, visible); err != nil {
				return err
			}
		}
		child = next
	}
	return nil
}

func (p *pageRegions) resolveLinks(ctx context.Context, doc *html.Node, base *url.URL) error {
	if p.baseHref != nil {
		var err error
		base, err = documentBase(base, p.baseHref.Val)
		if err != nil {
			return err
		}
	}
	remaining := maxHTMLMarkdownBytes
	for n := range doc.Descendants() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var key string
		switch n.DataAtom {
		case atom.A:
			key = "href"
		case atom.Img:
			key = "src"
		default:
			continue
		}
		for i := range n.Attr {
			attr := &n.Attr[i]
			if attr.Key != key {
				continue
			}
			link, err := documentLink(base, strings.TrimSpace(attr.Val))
			if err != nil {
				return err
			}
			remaining -= len(link)
			if remaining < 0 {
				return fmt.Errorf("HTML link expansion exceeds %d byte limit", maxHTMLMarkdownBytes)
			}
			attr.Val = link
		}
	}
	return ctx.Err()
}

// Only the first base with an href controls relative references, even if
// the href is invalid. In that case keep the final response URL.
func documentBase(base *url.URL, raw string) (*url.URL, error) {
	if len(raw) > maxWebURLBytes {
		return nil, fmt.Errorf("HTML base URL exceeds %d byte limit", maxWebURLBytes)
	}
	if ref, err := url.Parse(raw); err == nil {
		resolved := base.ResolveReference(ref)
		if len(resolved.String()) > maxWebURLBytes {
			return nil, fmt.Errorf("HTML base URL exceeds %d byte limit", maxWebURLBytes)
		}
		if resolved.Scheme == "http" || resolved.Scheme == "https" {
			return resolved, nil
		}
	}
	return base, nil
}

var markdownURLParens = strings.NewReplacer("(", "%28", ")", "%29")

func documentLink(base *url.URL, raw string) (string, error) {
	// Discard data URIs and other non-web schemes before the size check.
	if colon := strings.IndexByte(raw, ':'); colon >= 0 && !strings.ContainsAny(raw[:colon], "/?#") {
		if !strings.EqualFold(raw[:colon], "http") && !strings.EqualFold(raw[:colon], "https") {
			return "", nil
		}
	}
	if len(raw) > maxWebURLBytes {
		return "", fmt.Errorf("HTML link URL exceeds %d byte limit", maxWebURLBytes)
	}
	ref, err := url.Parse(raw)
	if err != nil || raw == "" {
		return "", nil
	}
	resolved := base.ResolveReference(ref)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return "", nil
	}
	absolute := markdownURLParens.Replace(resolved.String())
	if len(absolute) > maxWebURLBytes {
		return "", fmt.Errorf("HTML resolved URL exceeds %d byte limit", maxWebURLBytes)
	}
	return absolute, nil
}

type webRenderBudget struct {
	ctx       context.Context
	remaining int
}

func (w *webRenderBudget) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > w.remaining {
		return 0, fmt.Errorf("HTML rendering exceeds %d byte limit", maxHTMLMarkdownBytes)
	}
	w.remaining -= len(p)
	return len(p), nil
}

type webContextReader struct {
	ctx context.Context
	io.Reader
}

func (r *webContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// Common semantic content classes, independent of the source hostname.
func isDocumentBodyClass(value string) bool {
	for class := range strings.FieldsSeq(value) {
		switch class {
		case "doc-article-content", "article-content", "article-body", "document-content", "markdown-body", "post-content", "entry-content":
			return true
		}
	}
	return false
}

// Detect truncation instead of presenting an incomplete document as complete.
func readWebBody(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("web response exceeds %d byte limit", limit)
	}
	return body, nil
}

// Retry only transient HTTP responses, once. Transport/validation errors are
// left intact, and the original client timeout bounds both attempts together.
func doWebRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if client.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, client.Timeout)
		// The body is consumed by the caller, so cancellation must wait until
		// Close rather than invalidating a successful streaming response here.
		response, err := doWebAttempts(client, req.WithContext(ctx))
		if err != nil {
			cancel()
			return nil, err
		}
		response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancel}
		return response, nil
	}
	return doWebAttempts(client, req)
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

func doWebAttempts(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return resp, nil
	}
	delay := 250 * time.Millisecond
	if value := resp.Header.Get("Retry-After"); value != "" {
		seconds, err := strconv.Atoi(value)
		if err == nil && seconds >= 0 && seconds <= 2 {
			delay = time.Duration(seconds) * time.Second
		} else {
			return resp, nil // do not retry earlier than the server permits
		}
	}
	if req.Body != nil && req.GetBody == nil {
		return resp, nil
	}
	_ = resp.Body.Close()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
	}
	next := req.Clone(req.Context())
	if req.GetBody != nil {
		next.Body, err = req.GetBody()
		if err != nil {
			return nil, err
		}
	}
	return client.Do(next)
}

// finalizeContent applies the shared post-processing: drop ANSI escapes, report
// an empty page, optionally filter by the caller's hint, then trim the budget.
func finalizeContent(content, prompt string) string {
	return finalizeContentWithLimit(content, prompt, maxFetchRunes)
}

func finalizeContentWithLimit(content, prompt string, limit int) string {
	content = strings.TrimSpace(toolutil.StripAnsi(content))

	if content == "" {
		return "Page content is empty"
	}

	if prompt != "" {
		matched := false
		for _, keyword := range strings.Fields(prompt) {
			if strings.Contains(strings.ToLower(content), strings.ToLower(keyword)) {
				matched = true
				break
			}
		}
		content = extractRelevant(content, prompt)
		if !matched {
			content = "[Extraction hint did not match the retrieved content; the requested section may be missing. Returning available content.]\n\n" + content
		}
	}

	return truncateWebContent(content, limit)
}

// Keep the truncation notice inside the caller's content budget. Never let
// a clipped source look like a complete page or search response.
func truncateWebContent(content string, limit int) string {
	if len([]rune(content)) <= limit {
		return content
	}
	const notice = "\n\n[Content truncated; narrow the query or extraction hint for omitted details.]"
	if limit <= len([]rune(notice)) {
		return text.TruncateByRune(notice, limit)
	}
	return text.TruncateByRune(content, limit-len([]rune(notice))) + notice
}

func validateURL(rawURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return validateURLContext(ctx, rawURL)
}

func validateURLContext(ctx context.Context, rawURL string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(rawURL) > maxWebURLBytes {
		return fmt.Errorf("URL exceeds %d byte limit", maxWebURLBytes)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http/https allowed")
	}

	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("missing hostname")
	}

	if ip := net.ParseIP(host); ip != nil {
		if isPrivateIP(ip) {
			return fmt.Errorf("private network access denied")
		}
	} else {
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return fmt.Errorf("DNS lookup failed: %w", err)
		}
		for _, ip := range ips {
			if isPrivateIP(ip) {
				return fmt.Errorf("private network access denied")
			}
		}
	}

	return nil
}

func isPrivateIP(ip net.IP) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	privateBlocks := []string{
		"100.64.0.0/10",
		"198.18.0.0/15",
		"fec0::/10",
	}
	for _, cidr := range privateBlocks {
		_, block, _ := net.ParseCIDR(cidr)
		if block != nil && block.Contains(ip) {
			return true
		}
	}
	return false
}

func extractRelevant(content, prompt string) string {
	keywords := strings.Fields(prompt)
	if len(keywords) == 0 {
		return content
	}

	paragraphs := markdownParagraphs(content)
	selected := make([]bool, len(paragraphs))
	var headings [7]int
	for i := range headings {
		headings[i] = -1
	}
	found := false
	for i, p := range paragraphs {
		if level := paragraphHeading(p); level > 0 {
			headings[level] = i
			for deeper := level + 1; deeper < len(headings); deeper++ {
				headings[deeper] = -1
			}
		}
		pLower := strings.ToLower(p)
		for _, kw := range keywords {
			if strings.Contains(pLower, strings.ToLower(kw)) {
				found = true
				selected[i] = true
				for _, index := range headings {
					if index >= 0 {
						selected[index] = true
					}
				}
				// Keep adjacent explanation/warnings, without crossing a section.
				if i > 0 && paragraphHeading(p) == 0 && paragraphHeading(paragraphs[i-1]) == 0 {
					selected[i-1] = true
				}
				if i+1 < len(paragraphs) && paragraphHeading(paragraphs[i+1]) == 0 {
					selected[i+1] = true
				}
				break
			}
		}
	}
	if !found {
		return content
	}
	var relevant []string
	for i, paragraph := range paragraphs {
		if selected[i] {
			relevant = append(relevant, paragraph)
		}
	}
	return strings.Join(relevant, "\n\n")
}

// Blank lines delimit prose paragraphs, but belong to a fenced code block.
// Keeping the block atomic also prevents code comments becoming headings.
func markdownParagraphs(content string) []string {
	var paragraphs []string
	var lines []string
	var fence byte
	fenceLength := 0
	flush := func() {
		if len(lines) > 0 {
			paragraphs = append(paragraphs, strings.Join(lines, "\n"))
			lines = nil
		}
	}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != 0 {
			lines = append(lines, line)
			run := 0
			for run < len(trimmed) && trimmed[run] == fence {
				run++
			}
			if run >= fenceLength && strings.TrimSpace(trimmed[run:]) == "" {
				fence = 0
				flush()
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			flush()
			fence = trimmed[0]
			fenceLength = 0
			for fenceLength < len(trimmed) && trimmed[fenceLength] == fence {
				fenceLength++
			}
			lines = append(lines, line)
		} else if trimmed == "" {
			flush()
		} else {
			lines = append(lines, line)
		}
	}
	flush()
	return paragraphs
}

func paragraphHeading(paragraph string) int {
	line := strings.SplitN(strings.TrimSpace(paragraph), "\n", 2)[0]
	level := len(line) - len(strings.TrimLeft(line, "#"))
	if level > 0 && level <= 6 && len(line) > level && line[level] == ' ' {
		return level
	}
	return 0
}
