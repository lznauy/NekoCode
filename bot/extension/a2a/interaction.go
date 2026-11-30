package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/protocol"
	"nekocode/util/secrets"
)

// Input questions may be in history. Authorization details may be supplied
// out of band, so a missing status message need not be a previous question.
func pendingPrompt(task *a2a.Task) *a2a.Message {
	if task.Status.Message != nil || task.Status.State == a2a.TaskStateAuthRequired {
		return task.Status.Message
	}
	if len(task.History) == 0 {
		return nil
	}
	return task.History[len(task.History)-1]
}

const authorizationCompleted = "已在外部完成授权"

// Ask through the current interaction host. The model cannot invent a user
// decision, including when ordinary tool execution is set to full access.
func (m *Manager) answer(ctx context.Context, alias string, task *a2a.Task) (*a2a.Message, error) {
	prompt := pendingPrompt(task)
	authRequired := task.Status.State == a2a.TaskStateAuthRequired
	if m.ask == nil {
		return nil, fmt.Errorf("remote task requires a user interaction host")
	}
	if prompt == nil && !authRequired {
		return nil, fmt.Errorf("remote task requires user input; no prompt available")
	}
	if prompt != nil && (prompt.Role != a2a.MessageRoleAgent || prompt.ID == "" || (prompt.TaskID != "" && prompt.TaskID != task.ID) || (prompt.ContextID != "" && prompt.ContextID != task.ContextID)) {
		return nil, fmt.Errorf("remote prompt has no usable identity or belongs to a different task")
	}
	var lines []string
	var kind, interactionID string
	var questions []protocol.QuestionItem
	var promptParts a2a.ContentParts
	if prompt != nil {
		promptParts = prompt.Parts
	}
	for _, part := range promptParts {
		if part == nil {
			continue
		}
		if text := part.Text(); text != "" {
			lines = append(lines, text)
		}
		if authRequired && part.URL() != "" {
			lines = append(lines, string(part.URL()))
		}
		value, ok := part.Content.(a2a.Data)
		if !ok {
			continue
		}
		encoded, err := json.Marshal(value.Value)
		if err != nil {
			return nil, err
		}
		data, _ := value.Value.(map[string]any)
		id, hasID := data["interactionId"]
		typ, _ := data["type"].(string)
		// Third-party data may also use "type":"question". The interactionId
		// field distinguishes NekoCode's structured interaction envelope.
		if authRequired || !hasID || (typ != "question" && typ != "approval") {
			lines = append(lines, string(encoded))
			continue
		}
		if typ == "approval" {
			lines = append(lines, string(encoded))
		}
		interaction, _ := id.(string)
		if interaction == "" {
			return nil, fmt.Errorf("remote interaction is missing its ID")
		}
		if interactionID != "" {
			return nil, fmt.Errorf("ambiguous remote message contains multiple pending interactions")
		}
		interactionID, kind = interaction, typ
		if kind == "question" {
			var q struct {
				Questions []protocol.QuestionItem `json:"questions"`
			}
			if err = json.Unmarshal(encoded, &q); err != nil {
				return nil, err
			}
			if len(q.Questions) == 0 {
				return nil, fmt.Errorf("remote interaction has no questions")
			}
			questions = q.Questions
		}
	}
	if !authRequired && len(lines) == 0 && len(questions) == 0 {
		return nil, fmt.Errorf("remote task has no supported prompt")
	}
	label := "A2A · " + alias
	if len(questions) == 0 {
		q := protocol.QuestionItem{Header: label, Question: strings.Join(lines, "\n"), Custom: true}
		if authRequired {
			q.Question = strings.TrimSpace(q.Question + "\n请通过约定的外部渠道处理授权，再选择要告知该 Agent 的结果。")
			q.Custom = false
			q.Options = []protocol.QuestionOption{{Label: "拒绝授权"}, {Label: authorizationCompleted}}
		} else if kind == "approval" {
			q.Custom = false
			q.Options = []protocol.QuestionOption{{Label: "deny"}, {Label: "allow"}}
		}
		questions = []protocol.QuestionItem{q}
	} else {
		var titles []string
		for i := range questions {
			titles = append(titles, questions[i].Question)
			questions[i].Header = label + " · " + questions[i].Header
		}
		// NekoCode peers include a plain-text fallback containing the same
		// questions. Keep other text, such as a reason for asking again.
		fallback := strings.Join(titles, "\n")
		contextLines := slices.DeleteFunc(lines, func(line string) bool { return line == fallback })
		if len(contextLines) != 0 {
			questions[0].Question = strings.Join(contextLines, "\n") + "\n" + questions[0].Question
		}
	}
	if err := validatePrompt(questions); err != nil {
		return nil, err
	}
	answer := m.ask(protocol.QuestionRequest{Done: ctx.Done(), Questions: questions})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if answer.Rejected {
		return nil, fmt.Errorf("no user answer sent; task still needs input")
	}
	if err := answer.ValidateAnswers(questions); err != nil {
		return nil, fmt.Errorf("no user answer sent: %w", err)
	}
	var parts []*a2a.Part
	if kind == "question" {
		parts = []*a2a.Part{a2a.NewDataPart(map[string]any{"interactionId": interactionID, "answers": answer.Answers})}
	} else {
		text := answer.Answers[0][0]
		if authRequired {
			// ValidateAnswers already matched the user's selection against the two fixed options.
			text = "I decline the requested authorization."
			if strings.TrimSpace(answer.Answers[0][0]) == authorizationCompleted {
				text = "I have completed the requested authorization out of band."
			}
		}
		if kind == "approval" && text != "allow" && text != "deny" {
			return nil, fmt.Errorf("invalid approval decision")
		}
		parts = []*a2a.Part{a2a.NewTextPart(text)}
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, parts...)
	msg.TaskID, msg.ContextID = task.ID, task.ContextID
	if interactionID != "" {
		msg.SetMeta("interactionId", interactionID)
	}
	return msg, nil
}

// Keep user decisions tied to exactly the text and options shown by the host.
// Reject an unsafe or oversized prompt as a whole rather than truncating a decision.
func validatePrompt(questions []protocol.QuestionItem) error {
	const maxPromptBytes = 8192
	total := 0
	validText := func(s string) bool {
		total += len(s)
		return total <= maxPromptBytes && !strings.ContainsFunc(s, func(r rune) bool {
			return (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r)
		}) && secrets.Redact(s) == s
	}
	for _, q := range questions {
		if strings.TrimSpace(q.Question) == "" || !validText(q.Header) || !validText(q.Question) || (!q.Custom && len(q.Options) == 0) {
			return fmt.Errorf("remote question cannot be displayed safely or has no selectable answer")
		}
		seen := make(map[string]bool, len(q.Options))
		for _, option := range q.Options {
			label := option.Label
			if label == "" || strings.TrimSpace(label) != label || strings.ContainsAny(label, "\n\t") || seen[label] || !validText(label) || !validText(option.Description) {
				return fmt.Errorf("remote question contains an invalid or ambiguous option")
			}
			seen[label] = true
		}
	}
	return nil
}
