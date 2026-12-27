package api

import "nekocode/protocol"

const (
	SessionDefaultModel  = protocol.SessionDefaultModel
	SessionDefaultEffort = protocol.SessionDefaultEffort
)

// ModelSelection identifies the active provider and model.
type ModelSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// ModelOption describes one selectable model configuration for session
// config surfaces. ReasoningEfforts lists the effort values the model
// accepts; it is empty for models without controllable reasoning.
type ModelOption struct {
	Name               string   `json:"name"`
	Model              string   `json:"model"`
	ReasoningEffort    string   `json:"reasoning_effort,omitempty"`
	ReasoningEfforts   []string `json:"reasoning_efforts,omitempty"`
	ReasoningSource    string   `json:"reasoning_source,omitempty"`
	ReasoningReference string   `json:"reasoning_reference,omitempty"`
}

type MemoryScope string

const MemoryScopeProject MemoryScope = "project"

type MemorySection struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Empty   bool   `json:"empty"`
}

type MemoryView struct {
	Scope    MemoryScope     `json:"scope"`
	Path     string          `json:"path,omitempty"`
	Content  string          `json:"content"`
	Sections []MemorySection `json:"sections,omitempty"`
	Empty    bool            `json:"empty"`
}
