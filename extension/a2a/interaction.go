package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/internal/secrets"
	"nekocode/protocol"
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

// Only one structured interaction can own a reply. Other data remains
// visible in the prompt, including third-party data labelled "question".
type remotePrompt struct {
	id, kind  string
	Questions []protocol.QuestionItem `json:"questions"`
}

func (p *remotePrompt) dataLine(data a2a.Data, authRequired bool) (string, error) {
	encoded, err := json.Marshal(data.Value)
	if err != nil {
		return "", err
	}
	fields, _ := data.Value.(map[string]any)
	id, hasID := fields["interactionId"]
	kind, _ := fields["type"].(string)
	if authRequired || !hasID || (kind != "approval" && kind != "question") {
		return string(encoded), nil
	}
	interaction, _ := id.(string)
	if interaction == "" {
		return "", fmt.Errorf("remote interaction is missing its ID")
	}
	if p.id != "" {
		return "", fmt.Errorf("ambiguous remote message contains multiple pending interactions")
	}
	p.id, p.kind = interaction, kind
	if kind == "approval" {
		return string(encoded), nil
	}
	if err := json.Unmarshal(encoded, p); err != nil {
		return "", err
	}
	if len(p.Questions) == 0 {
		return "", fmt.Errorf("remote interaction has no questions")
	}
	return "", nil
}

func (p *remotePrompt) read(alias string, task *a2a.Task) error {
	prompt := pendingPrompt(task)
	authRequired := task.Status.State == a2a.TaskStateAuthRequired
	if prompt == nil && !authRequired {
		return fmt.Errorf("remote task requires user input; no prompt available")
	}
	if prompt != nil && (prompt.Role != a2a.MessageRoleAgent || prompt.ID == "" || (prompt.TaskID != "" && prompt.TaskID != task.ID) || (prompt.ContextID != "" && prompt.ContextID != task.ContextID)) {
		return fmt.Errorf("remote prompt has no usable identity or belongs to a different task")
	}
	var lines []string
	if prompt != nil {
		for _, part := range prompt.Parts {
			if part == nil {
				continue
			}
			var line string
			switch value := part.Content.(type) {
			case a2a.Text:
				line = string(value)
			case a2a.URL:
				if authRequired {
					line = string(value)
				}
			case a2a.Data:
				var err error
				line, err = p.dataLine(value, authRequired)
				if err != nil {
					return err
				}
			}
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	questions := p.Questions
	if !authRequired && len(lines) == 0 && len(questions) == 0 {
		return fmt.Errorf("remote task has no supported prompt")
	}
	label := "A2A · " + alias
	if len(questions) == 0 {
		q := protocol.QuestionItem{Header: label, Question: strings.Join(lines, "\n"), Custom: true}
		if authRequired {
			q.Question = strings.TrimSpace(q.Question + "\n请通过约定的外部渠道处理授权，再选择要告知该 Agent 的结果。")
			q.Custom = false
			q.Options = []protocol.QuestionOption{{Label: "拒绝授权"}, {Label: authorizationCompleted}}
		} else if p.kind == "approval" {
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
	p.Questions = questions
	return validatePrompt(questions)
}

// Ask through the current interaction host. The model cannot invent a user
// decision, including when ordinary tool execution is set to full access.
func (m *Manager) answer(ctx context.Context, alias string, task *a2a.Task) (*a2a.Message, error) {
	if m.ask == nil {
		return nil, fmt.Errorf("remote task requires a user interaction host")
	}
	var prompt remotePrompt
	if err := prompt.read(alias, task); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	answer := m.ask(protocol.QuestionRequest{Done: ctx.Done(), Questions: prompt.Questions})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if answer.Rejected {
		return nil, fmt.Errorf("no user answer sent; task still needs input")
	}
	if err := answer.ValidateAnswers(prompt.Questions); err != nil {
		return nil, fmt.Errorf("no user answer sent: %w", err)
	}
	var parts []*a2a.Part
	if prompt.kind == "question" {
		parts = []*a2a.Part{a2a.NewDataPart(map[string]any{"interactionId": prompt.id, "answers": answer.Answers})}
	} else {
		text := answer.Answers[0][0]
		if task.Status.State == a2a.TaskStateAuthRequired {
			// ValidateAnswers already matched the user's selection against the two fixed options.
			text = "I decline the requested authorization."
			if strings.TrimSpace(answer.Answers[0][0]) == authorizationCompleted {
				text = "I have completed the requested authorization out of band."
			}
		}
		if prompt.kind == "approval" && text != "allow" && text != "deny" {
			return nil, fmt.Errorf("invalid approval decision")
		}
		parts = []*a2a.Part{a2a.NewTextPart(text)}
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, parts...)
	msg.TaskID, msg.ContextID = task.ID, task.ContextID
	if prompt.id != "" {
		msg.SetMeta("interactionId", prompt.id)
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
