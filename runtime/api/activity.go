package api

import "context"

// SessionActivityReader serves the local session inspector. The index holds
// transcript positions so large arguments and results load only on selection.
type SessionActivityReader interface {
	SessionTurns(context.Context, string) ([]SessionTurn, error)
	SessionTurnText(string, SessionTurn) (TurnText, error)
	SessionCallDetail(string, SessionCall) (DisplayBlock, error)
}

type SessionTurn struct {
	Prompt           string // One-line preview for the turn picker.
	BackgroundReview bool   // Completion notice whose original question is unavailable.
	PromptSequences  []int
	AnswerSequence   int
	Calls            []SessionCall
}

type TurnText struct {
	Prompt, Answer string
}

type SessionCall struct {
	RunID, Name, ID, ArgsPreview    string
	Sequence, Index, ResultSequence int
	IsError                         bool
}
