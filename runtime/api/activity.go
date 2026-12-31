package api

import "context"

// SessionActivityReader serves the local session inspector. The index holds
// transcript positions so large arguments and results load only on selection.
type SessionActivityReader interface {
	SessionTurns(context.Context, string) ([]SessionTurn, error)
	SessionTurnText(string, SessionTurn) (TurnText, error)
	SessionCallDetail(string, SessionCall) (CallDetail, error)
}

type SessionTurn struct {
	Prompt            string // One-line preview for the turn picker.
	BackgroundReview  bool   // Completion notice whose original question is unavailable.
	PromptSequences   []int
	AnswerSequence    int
	ReasoningSequence int // Latest assistant sequence carrying reasoning when no final answer exists.
	Calls             []SessionCall
}

type TurnText struct {
	Prompt, Answer, Reasoning string
}

// CallDetail pairs a tool call and its result with the owning assistant's
// pre-call reasoning, keeping DisplayBlock scoped to conversation message blocks.
type CallDetail struct {
	DisplayBlock
	Reasoning string
}

type SessionCall struct {
	RunID, Name, ID, ArgsPreview    string
	Sequence, Index, ResultSequence int
	IsError                         bool
}
