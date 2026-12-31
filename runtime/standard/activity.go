package standard

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nekocode/internal/i18n"
	"nekocode/internal/interaction"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
)

// turnIndex lives for a single chronological scan. Only positions and short
// previews survive the scan. Loading details rechecks their ownership.
type turnIndex struct {
	language i18n.Language
	turns    []api.SessionTurn
	demands  map[string]int    // originating run to turn
	reviews  map[string]string // completion run to plan
	pending  map[string]int    // call ID to offset in the current turn

	runID          string
	current        int
	previousAnswer int
	sequence       int
}

func (a *adapter) SessionTurns(ctx context.Context, sessionID string) ([]api.SessionTurn, error) {
	index := turnIndex{
		language: i18n.FromContext(ctx, i18n.English),
		demands:  make(map[string]int),
		reviews:  make(map[string]string),
		pending:  make(map[string]int),
	}
	if err := a.bot.WalkSessionHistory(ctx, sessionID, index.add); err != nil {
		return nil, err
	}
	return index.turns, nil
}

func (t *turnIndex) add(msg types.Message) error {
	t.sequence++
	id := msg.Actor.RunID
	switch {
	case msg.Role == "user" && msg.Source == types.MessageSourceRuntimeEvent && id != "":
		plan := msg.ReviewPlanID
		if plan == "" { // Older transcripts store the identity only in the notice trailer.
			plan = backgroundresult.PromptPlanID(msg.Content)
		}
		if plan != "" {
			t.reviews[id] = plan
		}
	case msg.IsConversationUser():
		turn := t.selectTurn(id, true)
		if id != "" {
			t.demands[id] = t.current
		}
		turn.PromptSequences = append(turn.PromptSequences, t.sequence)
		if len(turn.PromptSequences) == 1 {
			turn.Prompt = interaction.ActivityPreview(protocol.VisibleInputText(msg.Content))
		}
	case msg.IsConversationAssistant():
		turn := t.selectTurn(id, false)
		clear(t.pending)
		if strings.TrimSpace(msg.ReasoningContent) != "" {
			turn.ReasoningSequence = t.sequence
		}
		if len(msg.ToolCalls) != 0 {
			turn.AnswerSequence = t.previousAnswer
		} else if strings.TrimSpace(msg.Content) != "" {
			turn.AnswerSequence = t.sequence
		}
		for i, call := range msg.ToolCalls {
			t.pending[call.ID] = len(turn.Calls)
			turn.Calls = append(turn.Calls, api.SessionCall{
				RunID: id, Name: call.Function.Name, ID: call.ID, Sequence: t.sequence, Index: i,
				ArgsPreview: interaction.ToolActivityBrief(call.Function.Name, call.Function.Arguments, t.language),
			})
		}
	case msg.IsToolResultForRun(t.runID):
		// A delayed result cannot start a turn or claim a newer call.
		if i, ok := t.pending[msg.ToolCallID]; ok {
			call := &t.turns[t.current].Calls[i]
			call.ResultSequence, call.IsError = t.sequence, msg.IsError
			delete(t.pending, msg.ToolCallID)
		}
	}
	return nil
}

func (t *turnIndex) selectTurn(id string, user bool) *api.SessionTurn {
	// Steering continues a run. With no run IDs, a user message starts a turn.
	plan := t.reviews[id]
	newRun := id != "" && id != t.runID && (t.runID != "" || plan != "")
	if len(t.turns) == 0 || newRun || (user && (id == "" || t.runID == "")) {
		// Only a recorded plan owner can join a completion to an earlier question.
		if owner, ok := t.demands[plan]; ok {
			t.current = owner
		} else {
			t.current = len(t.turns)
			t.turns = append(t.turns, api.SessionTurn{BackgroundReview: plan != ""})
		}
		t.previousAnswer = t.turns[t.current].AnswerSequence
		t.runID = id
		clear(t.pending)
	} else if id != "" {
		t.runID = id
	}
	return &t.turns[t.current]
}

func (a *adapter) SessionTurnText(sessionID string, turn api.SessionTurn) (api.TurnText, error) {
	sequences := slices.Clip(turn.PromptSequences)
	if turn.AnswerSequence != 0 {
		sequences = append(sequences, turn.AnswerSequence)
	} else if turn.ReasoningSequence != 0 {
		sequences = append(sequences, turn.ReasoningSequence)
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
		if !msg.IsConversationAssistant() || len(msg.ToolCalls) != 0 {
			return api.TurnText{}, errors.New("turn answer changed")
		}
		out.Answer = msg.PublicAssistantText()
		out.Reasoning = msg.ReasoningContent
	} else if turn.ReasoningSequence != 0 {
		msg := records[turn.ReasoningSequence]
		if !msg.IsConversationAssistant() {
			return api.TurnText{}, errors.New("turn reasoning changed")
		}
		out.Reasoning = msg.ReasoningContent
	}
	return out, nil
}

func (a *adapter) SessionCallDetail(sessionID string, call api.SessionCall) (api.CallDetail, error) {
	sequences := []int{call.Sequence}
	if call.ResultSequence != 0 {
		sequences = append(sequences, call.ResultSequence)
	}
	records, err := a.bot.HistoryRecords(sessionID, sequences)
	if err != nil {
		return api.CallDetail{}, err
	}
	msg := records[call.Sequence]
	if !msg.IsConversationAssistant() || call.Index < 0 || call.Index >= len(msg.ToolCalls) {
		return api.CallDetail{}, errors.New("tool call unavailable")
	}
	tc := msg.ToolCalls[call.Index]
	if msg.Actor.RunID != call.RunID || tc.ID != call.ID || tc.Function.Name != call.Name {
		return api.CallDetail{}, errors.New("tool call changed")
	}
	block := api.DisplayBlock{ToolName: call.Name, CallID: call.ID, Args: historyPreview(tc.Function.Arguments)}
	if call.ResultSequence != 0 {
		result := records[call.ResultSequence]
		if !result.IsToolResultForRun(call.RunID) || result.ToolCallID != call.ID {
			return api.CallDetail{}, errors.New("tool result changed")
		}
		output := result.Content
		if result.DeferredContent != "" {
			output = result.DeferredContent
		}
		block.Content, block.IsError = historyPreview(output), result.IsError
	}
	return api.CallDetail{DisplayBlock: block, Reasoning: msg.ReasoningContent}, nil
}
