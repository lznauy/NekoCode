package command

import (
	"context"
	"fmt"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/protocol"
)

// Handler owns command registration, execution, and selected-skill state.
type Handler struct {
	*Parser
	ctxMgr                            *ctxmgr.Manager
	selectedSequence, commandSequence int
}

// New creates a command handler and registers built-in and dynamic commands.
func New(deps Deps) *Handler {
	h := &Handler{Parser: NewParser()}
	h.RegisterAll(deps)
	return h
}

// RegisterAll (re)registers built-in commands. Dynamic skills are installed
// separately by RegisterSkills, and their state is preserved.
func (h *Handler) RegisterAll(deps Deps) {
	h.ctxMgr = deps.CtxMgr
	registerAll(h.Parser, deps)
}

// RegisterSkills publishes one loader for the current skill catalog.
// Loading and marking the chosen workflow belongs to the extension manager.
func (h *Handler) RegisterSkills(names []string, load func(string) (string, bool)) {
	h.replaceSkills(names, func(name, args string) (protocol.CommandResult, error) {
		if h.ctxMgr == nil || load == nil {
			return Handled("Skill context is unavailable.")
		}
		content, ok := load(name)
		if !ok {
			return Handled(fmt.Sprintf("Skill %q not found.", name))
		}
		h.ctxMgr.RemoveSkillWorkflow(h.commandSequence)
		sequence := h.ctxMgr.AddSkillWorkflow(name, content, "command")
		if args == "" {
			h.commandSequence = 0
			return Handled(fmt.Sprintf("Loaded skill %q.", name))
		}
		h.commandSequence = sequence
		return protocol.CommandResult{Action: protocol.CommandContinue}, nil
	})
}

// Execute expires a one-turn skill when ordinary conversation resumes.
// A local command never clears the active workflow.
func (h *Handler) Execute(ctx context.Context, cmd Command) (protocol.CommandResult, error) {
	if cmd.name == "" && h.commandSequence != 0 {
		h.ctxMgr.RemoveSkillWorkflow(h.commandSequence)
		h.commandSequence = 0
	}
	return cmd.Execute(ctx)
}

// SelectSkill keeps the selected workflow active until it is cleared or replaced.
func (h *Handler) SelectSkill(name, content string) {
	h.ClearSkill()
	h.selectedSequence = h.ctxMgr.AddSkillWorkflow(name, content, "selected")
}

func (h *Handler) ClearSkill() {
	h.ctxMgr.RemoveSkillWorkflow(h.selectedSequence)
	h.selectedSequence = 0
}

// ResetSkill forgets workflow identities after replacing the session context.
func (h *Handler) ResetSkill() {
	h.selectedSequence, h.commandSequence = 0, 0
}
