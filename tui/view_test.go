package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
	"nekocode/tui/components/message"
	"nekocode/tui/styles"
)

// TestResizeMessagesStableWidthOnKeystroke simulates the per-keystroke flow:
// with overflowing content, resizeMessages must keep the message dimensions
// stable (horizontal-scrollbar-aware: width stays full, height shrinks by 1
// for the bar) so View() does not invalidate the render cache every frame.
func TestResizeMessagesStableWidthOnKeystroke(t *testing.T) {
	sty := styles.DefaultStyles()
	m := &Model{
		Width:       80,
		Height:      24,
		state:       stateReady,
		Messages:    components.NewMessages(80, 10, &sty),
		Header:      components.NewHeader(80, "0"),
		Input:       components.NewInput(80),
		Suggestions: components.NewSuggestions(&sty),
		Scrollbar:   components.NewScrollbar(&sty),
	}

	// Add enough content to overflow the viewport so the horizontal scrollbar shows.
	big := strings.Repeat("paragraph of conversation text here\n\n", 40)
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: big})

	// Prime: first resize reserves 1 row for the horizontal scrollbar.
	m.resizeMessages()
	w1 := m.Messages.Width()
	h1 := m.Messages.Height()
	if w1 != 80 {
		t.Fatalf("expected full width 80 (horizontal scrollbar takes height, not width), got %d", w1)
	}

	// Simulate repeated keystrokes: each calls resizeMessages again.
	// Dimensions must stay stable so SetSize does not clear the cache.
	for i := 0; i < 5; i++ {
		m.resizeMessages()
		if m.Messages.Width() != w1 {
			t.Fatalf("resizeMessages iteration %d: width drifted to %d (want %d)", i, m.Messages.Width(), w1)
		}
		if m.Messages.Height() != h1 {
			t.Fatalf("resizeMessages iteration %d: height drifted to %d (want %d)", i, m.Messages.Height(), h1)
		}
	}
}

func TestResizeMessagesKeepsBottomWhenFollowing(t *testing.T) {
	sty := styles.DefaultStyles()
	m := &Model{
		Width:       80,
		Height:      24,
		state:       stateReady,
		Messages:    components.NewMessages(80, 10, &sty),
		Header:      components.NewHeader(80, "0"),
		Input:       components.NewInput(80),
		Suggestions: components.NewSuggestions(&sty),
		ConfirmBar:  components.NewConfirmBar(&sty),
		QuestionBar: components.NewQuestionBar(&sty),
		Scrollbar:   components.NewScrollbar(&sty),
	}

	big := strings.Repeat("remote output line\n", 80)
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: big})
	m.Messages.GotoBottom()
	if !m.Messages.AtBottom() {
		t.Fatal("expected initial bottom")
	}

	m.state = stateProcessing
	m.resizeMessages()
	if !m.Messages.AtBottom() {
		t.Fatal("resize while following should remain at bottom")
	}
}

func TestShortWindowKeepsActiveControlAndCursorVisible(t *testing.T) {
	for _, focus := range []string{"menu", "question", "custom", "queue", "queued menu", "queue editor"} {
		t.Run(focus, func(t *testing.T) {
			m, err := newChineseTestModel(&tickFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			var want string
			switch focus {
			case "menu":
				m.Suggestions.OpenMenu("模型", "", make([]controlruntime.CommandMenuItem, 10))
				want = "1/10"
			case "question", "custom":
				m.QuestionBar.SetRequest(&controlruntime.QuestionRequest{Questions: []controlruntime.QuestionItem{{
					Question: strings.Repeat("下一步做什么？", 14), Options: []controlruntime.QuestionOption{{Label: "选项"}}, Custom: true,
				}}}, func(controlruntime.QuestionReply) {})
				m.state = stateQuestioning
				want = "选项"
				if focus == "custom" {
					m.QuestionBar.Move(1)
					m.QuestionBar.Type(strings.Repeat("回答内容", 35) + "末")
					want = "末"
				}
			case "queue", "queued menu", "queue editor":
				m.transitionTo(stateProcessing)
				enqueueText(m, "等待发送")
				want = "待发送"
				switch focus {
				case "queued menu":
					m.Input.SetValue("/model")
					m.Suggestions.OpenMenu("模型", "", make([]controlruntime.CommandMenuItem, 10))
					want = "1/10"
				case "queue editor":
					queueKey(m, tea.KeyTab, tea.ModShift)
					queueKey(m, tea.KeyEnter, 0)
					m.Update(tea.PasteMsg{Content: strings.Repeat("待编辑文字", 64) + "末"})
					want = "末"
				}
			}
			for _, chat := range []bool{false, true} {
				if chat {
					m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("回答\n", 50)})
				}
				for _, size := range []tea.WindowSizeMsg{{Width: 36, Height: 10}, {Width: 60, Height: 14}, {Width: 80, Height: 22}, {Width: 120, Height: 40}} {
					m.Update(size)
					v := m.View()
					content := ansi.Strip(v.Content)
					lines := strings.Split(content, "\n")
					if len(lines) > size.Height || !strings.Contains(content, want) {
						t.Errorf("%dx%d chat=%t: %d rows, expected %q on screen", size.Width, size.Height, chat, len(lines), want)
					}
					if focus == "question" {
						if v.Cursor != nil {
							t.Errorf("inactive input cursor: %+v", v.Cursor)
						}
						continue
					}
					if c := v.Cursor; c == nil || c.X < 0 || c.X >= size.Width || c.Y < 0 || c.Y >= min(size.Height, len(lines)) {
						t.Errorf("%dx%d chat=%t: cursor %+v", size.Width, size.Height, chat, c)
					}
				}
			}
		})
	}
}

func TestWindowReflowKeepsFrameInsideTerminal(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 300, Height: 24})
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("wrapped answer ", 140)})
	m.resizeMessages()
	for _, width := range []int{40, 300, 60, 160} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		frame := m.View().Content
		if got := strings.Count(frame, "\n") + 1; got > 24 {
			t.Errorf("width %d: frame height %d exceeds terminal height 24", width, got)
		}
		firstHeight := m.Messages.Height()
		m.resizeMessages()
		if m.Messages.Height() != firstHeight {
			t.Errorf("width %d: viewport height needs a second resize: %d -> %d", width, firstHeight, m.Messages.Height())
		}
	}
}

func TestStreamGrowthKeepsFrameInsideTerminal(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: strings.Repeat("streamed answer ", 140)}})
	if got := strings.Count(m.View().Content, "\n") + 1; got > 24 {
		t.Fatalf("stream growth pushed frame beyond terminal: %d lines", got)
	}
}

func TestRepeatedViewPreservesManualScroll(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("reading older output ", 140)})
	m.View()
	m.Messages.ScrollBy(-5)
	m.Messages.SetFollow(false)
	wantOffset := m.Messages.ScrollY()
	for i := 0; i < 5; i++ {
		m.View()
		if m.Messages.ScrollY() != wantOffset || m.Messages.Follow {
			t.Fatal("view calibration moved a manually scrolled viewport")
		}
	}
}

func TestTerminalEventPreservesManualReadingPosition(t *testing.T) {
	for _, terminal := range []controlruntime.EventType{controlruntime.EventRunDone, controlruntime.EventRunFailed, controlruntime.EventRunCancelled} {
		t.Run(string(terminal), func(t *testing.T) {
			m, err := NewModel(&statusFakeBot{})
			if err != nil {
				t.Fatal(err)
			}
			m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
			m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Content: strings.Repeat("previous answer ", 160)})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
			m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventAssistantDelta, Payload: controlruntime.DeltaPayload{Delta: "new answer"}})
			m.View()
			m.Messages.ScrollBy(-10)
			m.Messages.SetFollow(false)
			wantIndex, wantLine := m.Messages.ViewportAnchor()
			m.handleRuntimeEvent(controlruntime.Event{Type: terminal, Payload: controlruntime.RunResult{Output: "new answer", Error: "interrupted"}})
			index, line := m.Messages.ViewportAnchor()
			if m.Messages.Follow || index != wantIndex || line != wantLine {
				t.Fatalf("terminal event moved reading position: %d,%d -> %d,%d", wantIndex, wantLine, index, line)
			}
		})
	}
}

func TestShortConversationAnchorsComposerAtBottom(t *testing.T) {
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	const termHeight = 36
	m.Update(tea.WindowSizeMsg{Width: 100, Height: termHeight})
	m.Messages.AddMessage(message.ChatMessage{Role: "assistant", Title: "Default", Content: "short reply"})
	v := m.View()
	lines := strings.Split(ansi.Strip(v.Content), "\n")
	if len(lines) != termHeight {
		t.Fatalf("short conversation collapsed frame to %d rows (want %d with bottom-anchored composer)", len(lines), termHeight)
	}
	if v.Cursor == nil || v.Cursor.Y < termHeight-8 {
		t.Fatalf("composer floated to top of terminal: cursor=%+v height=%d", v.Cursor, termHeight)
	}
}
