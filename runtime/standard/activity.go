package standard

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nekocode/bot/provider/types"
	"nekocode/interaction"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundresult"
	"nekocode/util/i18n"
	textutil "nekocode/util/text"
)

func (a *adapter) SessionTurns(ctx context.Context, sessionID string) ([]api.SessionTurn, error) {
	var turns []api.SessionTurn
	var runID string
	var sequence, current, previousAnswer int
	demands := make(map[string]int)
	reviewPlans := make(map[string]string)
	var pending map[string]int
	err := a.bot.WalkSessionHistory(ctx, sessionID, func(msg types.Message) error {
		sequence++
		id := msg.Actor.RunID
		if msg.Role == "user" && msg.Source == types.MessageSourceRuntimeEvent && id != "" {
			if plan := backgroundresult.PromptPlanID(msg.Content); plan != "" {
				reviewPlans[id] = plan
			}
			return nil
		}
		user := msg.IsConversationUser()
		if !user && msg.Role != "assistant" && msg.Role != "tool" {
			return nil
		}
		if msg.Role == "assistant" && msg.Source != "" && msg.Source != "assistant" {
			return nil
		}
		// A steering message can arrive inside the same execution. Older
		// transcripts lack run IDs, so use their user messages as boundaries.
		plan := reviewPlans[id]
		newRun := id != "" && id != runID && (runID != "" || plan != "")
		if len(turns) == 0 || newRun || (user && (id == "" || runID == "")) {
			// A completion can arrive after an unrelated question. Only a
			// recorded plan owner can identify the turn that it continues.
			owner, found := demands[plan]
			if found {
				current = owner
			} else {
				current = len(turns)
				turns = append(turns, api.SessionTurn{BackgroundReview: plan != ""})
			}
			previousAnswer = turns[current].AnswerSequence
			runID = id
			pending = nil
		}
		if id != "" {
			runID = id
		}
		turn := &turns[current]
		switch {
		case user:
			if id != "" {
				demands[id] = current
			}
			turn.PromptSequences = append(turn.PromptSequences, sequence)
			if len(turn.PromptSequences) > 1 {
				break
			}
			prompt := protocol.VisibleInputText(msg.Content)
			turn.Prompt = textutil.TruncateByRune(strings.Join(strings.Fields(textutil.NormalizeTerminalOutput(prompt)), " "), 160)
		case msg.Role == "assistant":
			if len(msg.ToolCalls) != 0 {
				turn.AnswerSequence = previousAnswer
			} else if strings.TrimSpace(msg.PublicAssistantText()) != "" {
				turn.AnswerSequence = sequence
			}
			pending = make(map[string]int, len(msg.ToolCalls))
			for i, call := range msg.ToolCalls {
				pending[call.ID] = len(turn.Calls)
				turn.Calls = append(turn.Calls, api.SessionCall{RunID: id, Name: call.Function.Name, ID: call.ID, ArgsPreview: interaction.ToolActivityBrief(call.Function.Name, call.Function.Arguments, i18n.FromContext(ctx, i18n.English)), Sequence: sequence, Index: i})
			}
		case msg.Role == "tool":
			if i, ok := pending[msg.ToolCallID]; ok {
				call := &turn.Calls[i]
				call.ResultSequence, call.IsError = sequence, msg.IsError
				delete(pending, msg.ToolCallID)
			}
		}
		return nil
	})
	return turns, err
}

func (a *adapter) SessionTurnText(sessionID string, turn api.SessionTurn) (api.TurnText, error) {
	sequences := turn.PromptSequences
	if turn.AnswerSequence != 0 {
		sequences = append(slices.Clip(sequences), turn.AnswerSequence)
	}
	records, err := a.bot.HistoryRecords(sessionID, sequences)
	if err != nil {
		return api.TurnText{}, err
	}
	var prompts []string
	for _, seq := range turn.PromptSequences {
		msg := records[seq]
		if !msg.IsConversationUser() {
			return api.TurnText{}, errors.New("turn prompt changed")
		}
		prompts = append(prompts, protocol.VisibleInputText(msg.Content))
	}
	out := api.TurnText{Prompt: strings.Join(prompts, "\n\n")}
	if turn.AnswerSequence != 0 {
		msg := records[turn.AnswerSequence]
		if msg.Role != "assistant" || len(msg.ToolCalls) != 0 {
			return api.TurnText{}, errors.New("turn answer changed")
		}
		out.Answer = msg.PublicAssistantText()
	}
	return out, nil
}

func (a *adapter) SessionCallDetail(sessionID string, call api.SessionCall) (api.DisplayBlock, error) {
	sequences := []int{call.Sequence}
	if call.ResultSequence != 0 {
		sequences = append(sequences, call.ResultSequence)
	}
	records, err := a.bot.HistoryRecords(sessionID, sequences)
	if err != nil {
		return api.DisplayBlock{}, err
	}
	msg := records[call.Sequence]
	if msg.Role != "assistant" || call.Index < 0 || call.Index >= len(msg.ToolCalls) {
		return api.DisplayBlock{}, errors.New("tool call unavailable")
	}
	tc := msg.ToolCalls[call.Index]
	if tc.ID != call.ID || tc.Function.Name != call.Name {
		return api.DisplayBlock{}, errors.New("tool call changed")
	}
	block := api.DisplayBlock{ToolName: call.Name, CallID: call.ID, Args: historyPreview(tc.Function.Arguments)}
	if call.ResultSequence != 0 {
		result := records[call.ResultSequence]
		if result.Role != "tool" || result.ToolCallID != call.ID {
			return api.DisplayBlock{}, errors.New("tool result changed")
		}
		output := result.Content
		if result.DeferredContent != "" {
			output = result.DeferredContent
		}
		block.Content, block.IsError = historyPreview(output), result.IsError
	}
	return block, nil
}
