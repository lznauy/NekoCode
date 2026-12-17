// Package core defines the protocol shared by tool implementations,
// executors, and agent runtimes.
package core

import (
	"context"
	"nekocode/protocol"
	"nekocode/tools/composeconfig"
)

// ExecutionMode controls whether a tool can run concurrently.
type ExecutionMode int

const (
	ModeParallel ExecutionMode = iota
	ModeSequential
)

type ToolCallItem struct {
	Hooks       Invocation `json:"-"`
	FromCompose bool       // Set by the host only, never from model arguments.
	ID          string
	Name        string // model-facing registered tool name
	Args        map[string]any

	// EffectiveName/EffectiveArgs identify a delegated target for governance,
	// audit, permission, and UI while Name/Args remain the executable proxy
	// call emitted by the model.
	EffectiveName string
	EffectiveArgs map[string]any
}

// Effective returns the governance identity of the call.
func (c ToolCallItem) Effective() (string, map[string]any) {
	if c.EffectiveName != "" {
		return c.EffectiveName, c.EffectiveArgs
	}
	return c.Name, c.Args
}

type ToolCallResult struct {
	PermissionDenied bool                      `json:"-"` // The permission policy or the user explicitly denied invocation.
	NonExecution     protocol.ToolNonExecution `json:"non_execution,omitzero"`
	// Cause preserves physical invocation errors for host classification. Error
	// remains the model-facing delivery text; later retries may have succeeded.
	Cause       error                 `json:"-"`
	DisplayDiff string                `json:"-"`
	ReadID      string                `json:"-"`
	Process     ProcessObservation    `json:"process,omitzero"`
	Evidence    protocol.ToolEvidence `json:"evidence,omitzero"`
	Artifact    protocol.ToolOutputArtifact
	ID          string
	Name        string
	Output      string
	Error       string
}

// EffectiveOutput returns Error if non-empty, otherwise Output.
func (r ToolCallResult) TextOutput() ToolOutput {
	text := r.Output
	if r.Error != "" {
		text = r.Error
	}
	return ToolOutput{Text: text, Artifact: r.Artifact, ReadID: r.ReadID, Process: r.Process}
}

func (r ToolCallResult) EffectiveOutput() string { return r.TextOutput().Render() }

// EventOutput renders the tool result for live observers.
func (r ToolCallResult) EventOutput() string {
	if r.Name == "shell" {
		return r.TextOutput().Text
	}
	receipt := r.EffectiveOutput()
	if r.Error == "" && r.Artifact.FullDiff && r.DisplayDiff != "" {
		return r.DisplayDiff + "\n" + receipt
	}
	return receipt
}

// Tool is the interface all tools implement.
type Tool interface {
	Name() string
	Description() string
	Parameters() []Parameter
	ExecutionMode(args map[string]any) ExecutionMode
	Execute(ctx context.Context, args map[string]any) (ToolOutput, error)
}

type Parameter struct {
	Name               string
	Type               string
	Required           bool
	Description        string
	Enum               []string
	Items              *Schema
	Properties         map[string]Schema
	RequiredProperties []string
}

// Schema describes nested tool input using the JSON Schema subset supported
// by both built-in providers.
type Schema struct {
	Type        string
	Description string
	Enum        []string
	Items       *Schema
	Properties  map[string]Schema
	Required    []string
}

type Descriptor struct {
	Name        string
	Description string
	Parameters  []Parameter
}

// PermissionRequest describes a capability a tool needs beyond its default
// sandbox. The executor may satisfy it from a persisted grant or ask the user.
type PermissionRequest struct {
	WritePaths   []string
	Reason       string
	Capabilities []string
	Scope        string
	Details      map[string]any
}

const (
	// Sandbox-granularity capabilities — when authorized, the command still
	// runs inside the sandbox; only the corresponding restriction is relaxed.
	CapNetOutbound = "net.outbound"  // share host network namespace for outbound/local network
	CapFsWritePath = "fs.write.path" // bind writable_roots argument dirs as read-write

	// CapProcessHost: run entirely on the host without any sandbox isolation.
	// Explicit remembered approvals may persist it for the project; allow-once
	// approvals remain bound to one call. Full/auto mode can also authorize it,
	// while explicit deny rules always take precedence.
	CapProcessHost = "process.host"
)

type RequiredPermissionError struct {
	Request PermissionRequest
}

func (e RequiredPermissionError) Error() string {
	if e.Request.Reason == "" {
		return "permission required"
	}
	return "permission required: " + e.Request.Reason
}

func (e RequiredPermissionError) PermissionRequest() PermissionRequest {
	return e.Request
}

// PermissionError is returned by tools when sandbox execution cannot proceed
// without an explicit grant.
type PermissionError interface {
	error
	PermissionRequest() PermissionRequest
}

// ComposeScript remains an alias for existing tool integrations.
type ComposeScript = composeconfig.Script
