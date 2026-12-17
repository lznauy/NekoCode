package catalog

import (
	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/contextrefs"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/index"
	"nekocode/tools/lsp"
	"nekocode/tools/media"
	"nekocode/tools/permission"
	"nekocode/tools/question"
	"nekocode/tools/refbridge"
	"nekocode/tools/shell"
	"nekocode/tools/task"
	"nekocode/tools/taskbridge"
	"nekocode/tools/todo"
	"nekocode/tools/workspace"
)

// Toolbox owns the builtin registry and the stateful runtimes shared by tools
// across settings changes, including shell processes, LSP servers and image receipts.
type Toolbox struct {
	Registry        *tools.Registry
	shell           *shell.ShellTool
	lsp             *lsp.LSPTool
	index           *index.IndexTool
	imageGen        *media.ImageGenTool
	imageUnderstand *media.ImageUnderstandTool
	reader          *read.ReadTool
	task            *task.TaskTool
	taskSubmit      *task.SubmitTool
	taskList        *task.TaskListTool
	taskResult      *task.ResultTool
	references      *contextrefs.Tool
	evidence        *contextrefs.Tool
	question        *question.Tool
	todo            *todo.UpdateTool
	workspace       *workspace.Manager
}

// ToolboxConfig groups configuration-dependent builtins without making the
// constructor signature grow for every optional tool.
type ToolboxConfig struct {
	Workspace             *workspace.Manager
	ImageGenModels        []config.ImageGenConfig
	ImageUnderstandModels []config.ImageUnderstandConfig
	// ExtraTools are host-supplied tools that persist across settings changes.
	ExtraTools []core.Tool
}

// NewToolboxWithConfig assembles a fresh registry with the full catalog.
func NewToolboxWithConfig(cfg ToolboxConfig) *Toolbox {
	manager := cfg.Workspace
	if manager == nil {
		manager = workspace.New("", nil)
	}
	e := &Toolbox{
		Registry: tools.New(), workspace: manager,
		shell: &shell.ShellTool{}, lsp: lsp.NewLSPTool(), index: index.NewIndexTool(),
		imageGen: media.NewImageGenTool(nil),
		task:     task.NewTaskTool(), taskSubmit: task.NewSubmitTool(), taskList: task.NewTaskListTool(), taskResult: task.NewResultTool(),
		references: contextrefs.New(), evidence: contextrefs.NewEvidence(),
		question: question.NewTool(), todo: &todo.UpdateTool{},
	}
	e.Registry.SetWorkspace(manager)
	e.registerBuiltins()
	e.Registry.RegisterAll(cfg.ExtraTools)
	e.SetMediaModels(cfg.ImageGenModels, cfg.ImageUnderstandModels)
	return e
}

// RegisterExtraTools preserves host registrations and updates the built-in
// reader's advice if the host added its own image inspector.
func (e *Toolbox) RegisterExtraTools(items ...core.Tool) {
	e.Registry.RegisterAll(items)
	e.syncReader()
}

func (e *Toolbox) Shell() *shell.ShellTool { return e.shell }

func (e *Toolbox) Workspace() *workspace.Manager { return e.workspace }

// ManagedProcessSummary returns volatile process state for the next model
// request. It is not persisted in conversation history.
func (e *Toolbox) ManagedProcessSummary() string {
	if e.shell == nil {
		return ""
	}
	return e.shell.ProcessSummary()
}

func (e *Toolbox) ManagedProcessSummaryFor(actor string) string {
	if e.shell == nil {
		return ""
	}
	return e.shell.ProcessSummaryFor(actor)
}

func (e *Toolbox) SetSessionID(id string) {
	if e.workspace != nil {
		e.workspace.SetSession(id)
	}
	if e.shell != nil {
		e.shell.SetSessionID(id)
	}
}

// StopSessionProcesses leaves temporary grants intact while a settings write
// or a deletion can still fail.
func (e *Toolbox) StopSessionProcesses(id string) error {
	if e == nil || id == "" || e.shell == nil {
		return nil
	}
	return e.shell.StopSession(id)
}

// CloseSession stops owned processes before revoking temporary workspace
// grants. On failure, callers must keep the current session active.
func (e *Toolbox) CloseSession(id string) error {
	if err := e.StopSessionProcesses(id); err != nil {
		return err
	}
	if e != nil && e.workspace != nil {
		e.workspace.DropSession(id)
	}
	return nil
}

// Close shuts down the stateful shell tool and LSP servers. It is nil-safe and
// idempotent: a second call is a no-op.
func (e *Toolbox) Close() error {
	if e.shell != nil {
		if err := e.shell.Shutdown(); err != nil {
			return err
		}
		e.shell = nil
	}
	if e.lsp != nil {
		e.lsp.Close()
		e.lsp = nil
	}
	if e.index != nil {
		if err := e.index.Close(); err != nil {
			return err
		}
		e.index = nil
	}
	return nil
}

// SetSandboxEngine injects the permission engine into the shell tool.
// Nil-safe: a no-op when the shell tool is gone (e.g. after Close).
func (e *Toolbox) SetSandboxEngine(engine *permission.Engine) {
	if e.shell != nil {
		e.shell.SetSandboxEngine(engine)
	}
}

// WireTaskRunner binds the concrete delegated-task runtime owned by the bot.
func (e *Toolbox) WireTaskRunner(run taskbridge.TaskRunner) {
	if e.task != nil {
		e.task.Wire(run)
		e.taskSubmit.Wire(run)
	}
}

func (e *Toolbox) WireTaskLister(list taskbridge.TaskLister) {
	if e.taskList != nil {
		e.taskList.Wire(list)
	}
}

// TaskLister returns the builtin provider only while that same tool is
// registered. A host override must not inherit the builtin task inventory.
func (e *Toolbox) TaskLister() taskbridge.TaskLister {
	if e == nil || e.taskList == nil {
		return nil
	}
	if active, _ := e.Registry.Get(e.taskList.Name()); active != e.taskList {
		return nil
	}
	return e.taskList.Lister()
}

// WireTaskResultReader binds a parent-scoped result reader. Child toolboxes
// remain unbound unless the host explicitly grants a narrower result scope.
func (e *Toolbox) WireTaskResultReader(read taskbridge.ResultReader) { e.taskResult.Wire(read) }

// WireInteraction binds application callbacks to the concrete builtin tools
// owned by this toolbox.
func (e *Toolbox) WireInteraction(ask protocol.QuestionFunc, todos protocol.TodoUpdateFunc) {
	if e.question != nil {
		e.question.SetQuestionFunc(ask)
	}
	if e.todo != nil {
		e.todo.SetApplyFn(todos)
	}
}

func (e *Toolbox) WireReferences(read refbridge.Reader) {
	e.references.Wire(read)
	e.evidence.Wire(read)
}
