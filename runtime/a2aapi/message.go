package a2aapi

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"errors"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	controlruntime "nekocode/runtime"
)

func messageText(message *a2a.Message) (string, error) {
	if message == nil || message.Role != a2a.MessageRoleUser {
		return "", a2a.NewError(a2a.ErrInvalidParams, "a user message is required")
	}
	var texts []string
	totalBytes := 0
	for _, part := range message.Parts {
		if part == nil {
			return "", a2a.NewError(a2a.ErrInvalidParams, "message contains an empty part")
		}
		if text, ok := part.Content.(a2a.Text); ok {
			if len(texts) > 0 {
				totalBytes++ // separator between text parts
			}
			totalBytes += len(text)
			if totalBytes > maxMessagePartBytes {
				return "", a2a.NewError(a2a.ErrInvalidParams, "message text exceeds size limit")
			}
			texts = append(texts, string(text))
			continue
		}
		if data := part.Data(); data != nil {
			encoded, err := json.Marshal(data)
			if err != nil || len(encoded) > maxMessagePartBytes {
				return "", a2a.NewError(a2a.ErrInvalidParams, "message data exceeds size limit")
			}
			continue
		}
		return "", a2a.NewError(a2a.ErrUnsupportedContentType, "NekoCode A2A currently accepts text/plain and structured interaction replies")
	}
	text := strings.Join(texts, "\n")
	if strings.TrimSpace(text) == "" {
		if hasDataPart(message) {
			return "", nil
		}
		return "", a2a.NewError(a2a.ErrInvalidParams, "message contains no text")
	}
	return text, nil
}

func validateProtocolIDs(execCtx *a2asrv.ExecutorContext) error {
	if execCtx == nil || execCtx.Message == nil {
		return a2a.NewError(a2a.ErrInvalidParams, "a message is required")
	}
	return validateMessageIDs(execCtx.TaskID, execCtx.ContextID, execCtx.Message.ID)
}

func validateIncomingMessage(message *a2a.Message) error {
	if message == nil {
		return a2a.NewError(a2a.ErrInvalidParams, "a message is required")
	}
	if err := validateMessageIDs(message.TaskID, message.ContextID, message.ID); err != nil {
		return err
	}
	_, err := messageText(message)
	return err
}

func validateMessageIDs(taskID a2a.TaskID, contextID, messageID string) error {
	if len(taskID) > maxProtocolIDBytes || len(contextID) > maxProtocolIDBytes || len(messageID) > maxProtocolIDBytes {
		return a2a.NewError(a2a.ErrInvalidParams, "task, context, or message ID exceeds size limit")
	}
	return nil
}

func hasDataPart(message *a2a.Message) bool {
	for _, part := range message.Parts {
		if part.Data() != nil {
			return true
		}
	}
	return false
}

func approvalDecision(message *a2a.Message, text string) (bool, error) {
	type decision struct {
		Allowed *bool `json:"allowed"`
	}
	structured, err := decodeReplyPart(message, func(d decision) bool { return d.Allowed != nil })
	if err != nil {
		return false, err
	}
	if structured != nil {
		return *structured.Allowed, nil
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "allow", "approve", "yes", "y", "允许", "批准", "是":
		return true, nil
	case "deny", "reject", "no", "n", "拒绝", "否":
		return false, nil
	default:
		return false, errors.New("reply with allow or deny")
	}
}

func questionReply(message *a2a.Message, text string, count int) (controlruntime.QuestionReply, error) {
	structured, err := decodeReplyPart(message, func(r controlruntime.QuestionReply) bool { return r.Rejected || r.Answers != nil })
	if err != nil {
		return controlruntime.QuestionReply{}, err
	}
	if structured != nil {
		return *structured, nil
	}
	answers := make([][]string, count)
	if count > 0 {
		answers[0] = []string{text}
	}
	return controlruntime.QuestionReply{Answers: answers}, nil
}

// An interaction ID or other metadata can arrive in a separate data part.
func decodeReplyPart[T any](message *a2a.Message, isDecision func(T) bool) (*T, error) {
	var result *T
	for _, part := range message.Parts {
		data := part.Data()
		if data == nil {
			continue
		}
		encoded, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		if encoded[0] != '{' {
			continue
		}
		var value T
		if err := json.Unmarshal(encoded, &value); err != nil {
			return nil, err
		}
		if isDecision(value) {
			if result != nil {
				return nil, errors.New("reply must contain a single structured decision")
			}
			result = &value
		}
	}
	return result, nil
}

// The SDK's in-memory task store clones interface-valued data parts through gob.
func init() {
	gob.Register(json.Number(""))
}

func statusMessage(execCtx *a2asrv.ExecutorContext, text string, data map[string]any) *a2a.Message {
	parts := []*a2a.Part{a2a.NewTextPart(text)}
	if data != nil {
		// SDK storage deep-copies parts through gob. Keep structured wire data
		// JSON-native rather than embedding runtime-specific Go slice types.
		encoded, err := json.Marshal(data)
		if err == nil {
			var normalized map[string]any
			decoder := json.NewDecoder(bytes.NewReader(encoded))
			decoder.UseNumber()
			if decoder.Decode(&normalized) == nil {
				parts = append(parts, a2a.NewDataPart(normalized))
			}
		}
	}
	return a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, parts...)
}

func senderName(execCtx *a2asrv.ExecutorContext) string {
	if execCtx.User != nil && execCtx.User.Name != "" {
		return execCtx.User.Name
	}
	return "A2A client"
}

func deltaText(payload any) string {
	if delta, ok := payload.(controlruntime.DeltaPayload); ok {
		return delta.Delta
	}
	return ""
}

func messageContent(payload any) string {
	if message, ok := payload.(controlruntime.MessagePayload); ok {
		return message.Content
	}
	return ""
}

func runError(payload any) string {
	if result, ok := payload.(controlruntime.RunResult); ok && result.Error != "" {
		return result.Error
	}
	return "NekoCode run failed"
}

func formatQuestions(view controlruntime.QuestionView) string {
	var lines []string
	for _, question := range view.Questions {
		lines = append(lines, question.Question)
	}
	if len(lines) == 0 {
		return "Additional input is required."
	}
	return strings.Join(lines, "\n")
}
