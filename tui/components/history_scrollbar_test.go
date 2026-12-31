package components

import (
	"math"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nekocode/tui/components/message"
	"nekocode/tui/styles"
)

func TestHistoryUpDoesNotSkipFirstRealMessage(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewMessages(80, 10, &sty)
	m.ReplaceHistoryWindow([]message.ChatMessage{{Role: "user", Content: "first\nmessage"}, {Role: "assistant", Content: "second\nmessage"}}, 10, 11, 20, true, false)
	called := false
	m.SetHistoryPageHandler(func(int) tea.Cmd { called = true; return nil })
	m.RestoreViewportAnchor(1, 0)
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if called {
		t.Fatal("Up skipped the first real message to load an older page")
	}
}

func TestHistoryNavigationIsNotInsertedIntoConversation(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewMessages(80, 10, &sty)
	messages := []message.ChatMessage{{Role: "user", Content: "actual conversation"}}
	m.ReplaceHistoryWindow(messages, 1, 8, 8, false, false)
	if m.Len() != 1 {
		t.Fatal("fully loaded conversation contains navigation metadata")
	}
	m.ReplaceHistoryWindow(messages, 9, 16, 24, true, true)
	if m.Len() != 1 {
		t.Fatal("page navigation must be separate from messages")
	}
	if strings.Contains(m.Render(), "记录") || strings.Contains(m.Render(), "较新") {
		t.Fatal("history status leaked into conversation")
	}
}

func TestHistoryScrollbarStaysContinuousAcrossWindows(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewMessages(80, 10, &sty)
	items := make([]message.ChatMessage, 100)
	for i := range items {
		items[i] = message.ChatMessage{Role: "user", Content: strings.Repeat("line\n", 3)}
	}
	m.ReplaceHistoryWindow(items, 9901, 10000, 10000, true, false)
	_, _, newest := m.ScrollbarMetrics()
	if newest != 1 {
		t.Fatalf("newest history must reach the end: %v", newest)
	}
	m.ScrollToTop()
	_, _, boundary := m.ScrollbarMetrics()
	if math.Abs(boundary-0.99) > 1e-9 {
		t.Fatalf("top of newest window reset to local progress: %v", boundary)
	}
	m.ReplaceHistoryWindow(items, 9801, 9900, 10000, true, true)
	_, _, older := m.ScrollbarMetrics()
	if math.Abs(older-boundary) > 1e-9 {
		t.Fatalf("loading an adjacent older window jumped: %v -> %v", boundary, older)
	}
	m.ScrollToTop()
	_, _, olderTop := m.ScrollbarMetrics()
	if olderTop >= older || math.Abs(olderTop-0.98) > 1e-9 {
		t.Fatalf("scrolling older must advance within its global range: %v", olderTop)
	}
	// Returning to the newer page starts at its top, at the same boundary.
	m.ReplaceHistoryWindow(items, 9901, 10000, 10000, true, false)
	m.ScrollToTop()
	_, _, newerTop := m.ScrollbarMetrics()
	if math.Abs(newerTop-older) > 1e-9 {
		t.Fatalf("returning newer jumped: %v -> %v", older, newerTop)
	}
	m.ReplaceHistoryWindow(items, 1, 100, 10000, false, true)
	m.ScrollToTop()
	_, _, oldest := m.ScrollbarMetrics()
	if oldest != 0 {
		t.Fatalf("oldest history must reach the beginning: %v", oldest)
	}
}

func TestShortHistoryWindowStillShowsGlobalScrollbar(t *testing.T) {
	sty := styles.DefaultStyles()
	m := NewMessages(80, 30, &sty)
	m.ReplaceHistoryWindow([]message.ChatMessage{{Role: "user", Content: "short page"}}, 50, 50, 100, true, true)
	total, viewport, percent := m.ScrollbarMetrics()
	bar := NewScrollbar(&sty)
	bar.Update(total, viewport, percent)
	if total <= viewport || bar.ViewHorizontal(80) == "" || percent != 0.5 {
		t.Fatalf("short window lost its global position: height=%d viewport=%d position=%v", total, viewport, percent)
	}
	m.ReplaceHistoryWindow([]message.ChatMessage{{Role: "user", Content: strings.Repeat("new session\n", 100)}}, 0, 0, 0, false, false)
	total, _, percent = m.ScrollbarMetrics()
	if total != m.TotalContentHeight() || percent != m.ScrollPercent() {
		t.Fatal("session replacement retained previous history coordinates")
	}
}

func TestSequenceScrollbarStaysMonotonicAcrossOverlappingToolHeavyWindows(t *testing.T) {
	sty := styles.DefaultStyles()
	// Simulate Page 0 [2701..3100]: one 3-line collapsed shell block (seq 2701..2900)
	// followed by a tall 80-line prose answer (seq 3100).
	page0 := []message.ChatMessage{
		{Sequence: 2900, Role: "assistant", Content: "shell summary\nline 2"},
		{Sequence: 3100, Role: "assistant", Content: strings.Repeat("prose answer line\n", 80)},
	}
	// Overlapping Page 1 [2401..2950]: 80-line older prose (seq 2700) followed by
	// the same shell summary (seq 2900) and part of the newer answer (seq 2950).
	page1 := []message.ChatMessage{
		{Sequence: 2700, Role: "assistant", Content: strings.Repeat("older prose line\n", 80)},
		{Sequence: 2900, Role: "assistant", Content: "shell summary\nline 2"},
		{Sequence: 2950, Role: "assistant", Content: strings.Repeat("prose answer line\n", 40)},
	}

	m0 := NewMessages(80, 12, &sty)
	m0.ReplaceHistoryWindow(page0, 2701, 3100, 3100, true, false)
	_, _, bottomPct := m0.ScrollbarMetrics()
	if bottomPct != 1 {
		t.Fatalf("bottom of newest window = %v, want 1", bottomPct)
	}
	m0.ScrollToTop()
	_, _, topOfPage0 := m0.ScrollbarMetrics()

	m1 := NewMessages(80, 12, &sty)
	m1.ReplaceHistoryWindow(page1, 2401, 2950, 3100, true, true)
	m1.ContinueHistoryScroll(m0, -1)
	_, _, afterScrollUp := m1.ScrollbarMetrics()
	if afterScrollUp > topOfPage0 {
		t.Fatalf("scrolling UP across overlapping page jumped scrollbar RIGHT: %v -> %v", topOfPage0, afterScrollUp)
	}
	if topOfPage0-afterScrollUp > 0.05 {
		t.Fatalf("scrolling UP 1 line caused excessive scrollbar jump: %v -> %v", topOfPage0, afterScrollUp)
	}
}

func TestHorizontalScrollbarKeepsLegibleThumbOnHugeTranscript(t *testing.T) {
	sty := styles.DefaultStyles()
	bar := NewScrollbar(&sty)
	bar.Update(12000, 28, 1.0)
	track := bar.ViewHorizontal(120)
	if track == "" {
		t.Fatal("expected visible horizontal scrollbar")
	}
	// On width 120, minThumb = max(4, 120/24) = 5; at percent=1.0 the thumb sits flush right.
	wantThumb := sty.Primary.Render(strings.Repeat(styles.Horizontal, 5))
	wantLeft := sty.Border.Render(strings.Repeat(styles.Horizontal, 115))
	if track != wantLeft+wantThumb {
		t.Fatalf("unexpected flush-right horizontal scrollbar track: got len=%d want len=%d", len(track), len(wantLeft+wantThumb))
	}
}
