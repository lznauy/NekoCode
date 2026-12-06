package connect

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	controlruntime "nekocode/runtime"
)

// QuestionTracker tracks pending questions so text-based channels can offer
// /answer (and channels with buttons can resolve option picks). It is fed by
// the IntentQuestion / IntentQuestionResolved intents a sink receives.
type QuestionTracker struct {
	mu      sync.Mutex
	pending map[string]controlruntime.QuestionView
	order   []string
}

func NewQuestionTracker() *QuestionTracker {
	return &QuestionTracker{pending: make(map[string]controlruntime.QuestionView)}
}

// Add records a pending question.
func (t *QuestionTracker) Add(view controlruntime.QuestionView) {
	if view.ID == "" {
		return
	}
	t.mu.Lock()
	if _, exists := t.pending[view.ID]; exists {
		t.removeLocked(view.ID)
	}
	t.pending[view.ID] = view.Clone()
	t.order = append(t.order, view.ID)
	t.mu.Unlock()
}

// Remove drops a question (resolved or dismissed). It is safe to call with
// unknown IDs.
func (t *QuestionTracker) Remove(id string) {
	t.mu.Lock()
	t.removeLocked(id)
	t.mu.Unlock()
}

func (t *QuestionTracker) removeLocked(id string) {
	if i := slices.Index(t.order, id); i >= 0 {
		t.order = slices.Delete(t.order, i, i+1)
		delete(t.pending, id)
	}
}

// Clear drops all tracked questions when a connector's authorized identity
// changes. This prevents a newly paired user from targeting the prior user's
// implicit "last question" with /answer.
func (t *QuestionTracker) Clear() {
	t.mu.Lock()
	clear(t.pending)
	t.order = nil
	t.mu.Unlock()
}

// View returns the pending question view, for channels rendering options.
func (t *QuestionTracker) View(id string) (controlruntime.QuestionView, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.pending[id]
	return v.Clone(), ok
}

// LastID returns the most recently added still-pending question ID.
func (t *QuestionTracker) LastID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastIDLocked()
}

func (t *QuestionTracker) lastIDLocked() string {
	if len(t.order) == 0 {
		return ""
	}
	return t.order[len(t.order)-1]
}

// BuildReply builds a reply from raw text; an empty questionID targets the
// most recent pending question. Multi-part questions take "|"-separated
// parts; option questions accept option numbers or (prefixes of) labels,
// comma-separated for multi-select.
func (t *QuestionTracker) BuildReply(questionID, raw string) (controlruntime.QuestionReply, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	view, id, err := t.resolveLocked(questionID)
	if err != nil {
		return controlruntime.QuestionReply{}, "", err
	}
	reply, err := buildQuestionReply(view, raw)
	if err != nil {
		return controlruntime.QuestionReply{}, "", err
	}
	return reply, id, nil
}

// BuildOptionReply builds a reply for a single-select question from an
// option index.
func (t *QuestionTracker) BuildOptionReply(questionID string, optionIndex int) (controlruntime.QuestionReply, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	view, id, err := t.resolveLocked(questionID)
	if err != nil {
		return controlruntime.QuestionReply{}, "", err
	}
	if len(view.Questions) != 1 {
		return controlruntime.QuestionReply{}, "", fmt.Errorf("question %s requires text answer", id)
	}
	item := view.Questions[0]
	if item.Multiple || optionIndex < 0 || optionIndex >= len(item.Options) {
		return controlruntime.QuestionReply{}, "", fmt.Errorf("question %s requires text answer", id)
	}
	return controlruntime.QuestionReply{Answers: [][]string{{item.Options[optionIndex].Label}}}, id, nil
}

// BuildMultiOptionReply builds a reply for a multi-select question from the
// selected option indices. At least one index is required.
func (t *QuestionTracker) BuildMultiOptionReply(questionID string, indices []int) (controlruntime.QuestionReply, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	view, id, err := t.resolveLocked(questionID)
	if err != nil {
		return controlruntime.QuestionReply{}, "", err
	}
	if len(view.Questions) != 1 || !view.Questions[0].Multiple {
		return controlruntime.QuestionReply{}, "", fmt.Errorf("question %s is not a multi-select question", id)
	}
	item := view.Questions[0]
	selected := make([]bool, len(item.Options))
	for _, index := range indices {
		if index < 0 || index >= len(selected) {
			return controlruntime.QuestionReply{}, "", fmt.Errorf("question %s: option index %d is out of range", id, index)
		}
		selected[index] = true
	}
	var labels []string
	for i, opt := range item.Options {
		if selected[i] {
			labels = append(labels, opt.Label)
		}
	}
	if len(labels) == 0 {
		return controlruntime.QuestionReply{}, "", fmt.Errorf("请至少选择一项")
	}
	return controlruntime.QuestionReply{Answers: [][]string{labels}}, id, nil
}

// Reject resolves the question ID (defaulting to the latest) for a dismiss.
func (t *QuestionTracker) Reject(questionID string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, id, err := t.resolveLocked(questionID)
	return id, err
}

func (t *QuestionTracker) resolveLocked(questionID string) (controlruntime.QuestionView, string, error) {
	if strings.TrimSpace(questionID) == "" {
		questionID = t.lastIDLocked()
	}
	view, ok := t.pending[questionID]
	if !ok {
		return controlruntime.QuestionView{}, "", fmt.Errorf("question %s is not pending", questionID)
	}
	return view, questionID, nil
}

func buildQuestionReply(qv controlruntime.QuestionView, raw string) (controlruntime.QuestionReply, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return controlruntime.QuestionReply{}, fmt.Errorf("empty answer")
	}
	parts := splitAnswerParts(raw, len(qv.Questions))
	if len(parts) != len(qv.Questions) {
		return controlruntime.QuestionReply{}, fmt.Errorf("expected %d answer parts separated by |, got %d", len(qv.Questions), len(parts))
	}
	answers := make([][]string, len(qv.Questions))
	for i, item := range qv.Questions {
		parsed, err := parseQuestionAnswer(item, parts[i])
		if err != nil {
			return controlruntime.QuestionReply{}, fmt.Errorf("question %d: %w", i+1, err)
		}
		answers[i] = parsed
	}
	return controlruntime.QuestionReply{Answers: answers}, nil
}

func splitAnswerParts(raw string, count int) []string {
	if count <= 1 {
		return []string{strings.TrimSpace(raw)}
	}
	parts := strings.Split(raw, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func parseQuestionAnswer(item controlruntime.QuestionItem, raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("empty answer")
	}
	if len(item.Options) == 0 {
		return []string{raw}, nil
	}
	var answers []string
	for raw != "" {
		token := raw
		if item.Multiple {
			token, raw = nextMultiSelectToken(raw, item.Options)
		} else {
			raw = ""
		}
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		label, ok := matchQuestionOption(item.Options, token)
		if !ok {
			if item.Custom {
				answers = append(answers, token)
				continue
			}
			return nil, fmt.Errorf("unknown option %q", token)
		}
		answers = append(answers, label)
	}
	if len(answers) == 0 {
		return nil, fmt.Errorf("empty answer")
	}
	return answers, nil
}

// Prefer a complete displayed label over a comma within it. Numeric choices
// can still select individual options when their labels are ambiguous.
func nextMultiSelectToken(raw string, options []controlruntime.QuestionOption) (string, string) {
	raw = strings.TrimSpace(raw)
	var longest, remainder string
optionsLoop:
	for _, opt := range options {
		commas := strings.Count(opt.Label, ",")
		if commas == 0 {
			continue
		}
		// Locate the token boundary in the input itself. Case conversion
		// can change the byte length of a label.
		start := 0
		for range commas {
			comma := strings.IndexByte(raw[start:], ',')
			if comma < 0 {
				continue optionsLoop
			}
			start += comma + 1
		}
		last, tail, _ := strings.Cut(raw[start:], ",")
		token := strings.TrimSpace(raw[:start+len(last)])
		if len(token) > len(longest) && strings.ToLower(token) == strings.ToLower(opt.Label) {
			longest, remainder = token, tail
		}
	}
	if longest != "" {
		return longest, remainder
	}
	token, rest, _ := strings.Cut(raw, ",")
	return token, rest
}

func matchQuestionOption(options []controlruntime.QuestionOption, token string) (string, bool) {
	if idx, err := strconv.Atoi(token); err == nil {
		idx--
		if idx >= 0 && idx < len(options) {
			return options[idx].Label, true
		}
	}
	// Exact labels take precedence over another option's prefix.
	for _, opt := range options {
		if token == opt.Label {
			return opt.Label, true
		}
	}
	folded := strings.ToLower(token)
	var matched string
	matches, exactMatches := 0, 0
	var exact string
	for _, opt := range options {
		label := strings.ToLower(opt.Label)
		if label == folded {
			exact = opt.Label
			exactMatches++
		}
		if strings.HasPrefix(label, folded) {
			matched = opt.Label
			matches++
		}
	}
	if exactMatches == 1 {
		return exact, true
	}
	if matches == 1 {
		return matched, true
	}
	return "", false
}

// ParseAnswerCommand splits "/answer [question-id] <answer>" into its parts;
// the ID is optional and defaults to the tracker's latest pending question.
func ParseAnswerCommand(text string) (questionID, answer string) {
	rest := strings.TrimSpace(strings.TrimPrefix(text, "/answer"))
	if rest == "" {
		return "", ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", ""
	}
	digits, prefixed := strings.CutPrefix(fields[0], "q_")
	if prefixed && digits != "" && strings.Trim(digits, "0123456789") == "" {
		return fields[0], strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
	}
	return "", rest
}
