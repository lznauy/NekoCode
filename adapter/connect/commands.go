package connect

import (
	"context"
	"strings"
	"unicode"

	controlruntime "nekocode/runtime"
)

// CommandHandler parses the text commands shared by IM connectors
// (/stop, /approve, /always, /reject, and — when Questions is set —
// /answer and /dismiss) and drives the runtime accordingly.
// Channels compose it and fall through to their own commands (or message
// submission) when Handle reports handled=false.
type CommandHandler struct {
	RT controlruntime.ConnectorRuntime

	// Questions enables /answer and /dismiss when set. Channels feed it
	// from the IntentQuestion / IntentQuestionResolved intents their sink
	// receives.
	Questions *QuestionTracker
}

// Handle executes a shared command. handled is false when text is not one
// of the shared commands — the channel should then try its own commands or
// submit the text as a message. The returned reply is meant to be sent back
// to the chat ("" means send nothing, e.g. after a successful /stop reply
// is already included).
func (h CommandHandler) Handle(ctx context.Context, text string) (reply string, handled bool) {
	text = strings.TrimSpace(text)
	command, args := text, ""
	if end := strings.IndexFunc(text, unicode.IsSpace); end >= 0 {
		command, args = text[:end], strings.TrimSpace(text[end:])
	}
	switch {
	case text == "/stop":
		return errReply("已请求停止。", h.RT.CancelRun(ctx, "")), true
	case command == "/approve" || command == "/always" || command == "/reject":
		if args == "" {
			return "用法: " + command + " <审批 ID>", true
		}
		decision := controlruntime.ApprovalDecision{Allowed: command != "/reject", Remember: command == "/always"}
		err := h.RT.DecideApproval(ctx, args, decision)
		switch command {
		case "/approve":
			return errReply("已批准。", err), true
		case "/always":
			return errReply("已记住并允许。", err), true
		default:
			return errReply("已拒绝。", err), true
		}
	case h.Questions != nil && command == "/answer":
		id, answer := ParseAnswerCommand(text)
		if answer == "" {
			return "用法: /answer <回答内容>", true
		}
		if id == "" && h.Questions.LastID() == "" {
			return "当前没有待回答的问题。", true
		}
		reply, resolvedID, err := h.Questions.BuildReply(id, answer)
		if err == nil {
			err = h.RT.AnswerQuestion(ctx, resolvedID, reply)
		}
		if err != nil {
			return errReply("", err), true
		}
		h.Questions.Remove(resolvedID)
		return "答案已发送。", true
	case h.Questions != nil && command == "/dismiss":
		resolvedID, err := h.Questions.Reject(args)
		if err == nil {
			err = h.RT.AnswerQuestion(ctx, resolvedID, controlruntime.QuestionReply{Rejected: true})
		}
		if err != nil {
			return errReply("", err), true
		}
		h.Questions.Remove(resolvedID)
		return "已忽略。", true
	default:
		return "", false
	}
}

func errReply(ok string, err error) string {
	if err != nil {
		return "错误: " + err.Error()
	}
	return ok
}
