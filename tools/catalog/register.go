package catalog

import (
	"nekocode/internal/config"
	"nekocode/tools"
	"nekocode/tools/compose"
	"nekocode/tools/diff"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/list"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/filesystem/search"
	"nekocode/tools/filesystem/tree"
	"nekocode/tools/filesystem/write"
	"nekocode/tools/media"
	"nekocode/tools/shell"
	"nekocode/tools/task"
	"nekocode/tools/todo"
	"nekocode/tools/web"
)

func (e *Toolbox) registerBuiltins() {
	r := e.Registry
	plan := tools.RegistrationOptions{PlanAllowed: true, DelegationAllowed: true}
	r.RegisterWithOptions(e.shell, tools.RegistrationOptions{
		DelegationAllowed: true,
		CoordinatorTool:   e.shell.VerificationView(),
		Privileged:        e.shell.ExecuteWithPermission,
		PermissionPlan:    e.shell.PermissionPlan,
	})
	r.RegisterWithOptions(shell.NewProcessTool(e.shell), tools.RegistrationOptions{DelegationAllowed: true})
	writeTool := &write.WriteTool{}
	r.RegisterWithOptions(writeTool, tools.RegistrationOptions{Preview: writeTool.PreviewContext, DelegationAllowed: true, CoordinatorAllowed: true})
	r.RegisterWithOptions(&list.ListTool{}, plan)
	r.RegisterWithOptions(&tree.TreeTool{}, plan)
	r.RegisterWithOptions(&search.GlobTool{}, plan)
	editTool := &edit.EditTool{}
	r.RegisterWithOptions(editTool, tools.RegistrationOptions{Preview: editTool.PreviewContext, DelegationAllowed: true, CoordinatorAllowed: true})
	r.RegisterWithOptions(&search.GrepTool{}, plan)
	r.RegisterWithOptions(web.NewWebSearchTool(), plan)
	r.RegisterWithOptions(web.NewWebFetchTool(), plan)
	r.RegisterWithOptions(web.NewWebExtractTool(), plan)
	r.RegisterWithOptions(e.question, tools.RegistrationOptions{CoordinatorAllowed: true})
	r.RegisterWithOptions(&todo.CreateTool{UpdateTool: e.todo}, tools.RegistrationOptions{CoordinatorAllowed: true, PlanAllowed: true})
	r.RegisterWithOptions(e.todo, tools.RegistrationOptions{CoordinatorAllowed: true, PlanAllowed: true})
	r.RegisterWithOptions(&compose.Tool{}, tools.RegistrationOptions{StandardOnly: true, ExplicitRoleOnly: true})
	r.Register(e.task)
	r.RegisterWithOptions(e.taskSubmit, tools.RegistrationOptions{CoordinatorAllowed: true, CoordinatorOnly: true})
	r.RegisterWithOptions(&task.CancelTool{}, tools.RegistrationOptions{CoordinatorAllowed: true, CoordinatorOnly: true})
	r.RegisterWithOptions(e.taskResult, tools.RegistrationOptions{CoordinatorAllowed: true, PlanAllowed: true})
	r.RegisterWithOptions(&task.BatchTool{}, tools.RegistrationOptions{StandardOnly: true})
	r.RegisterWithOptions(e.taskList, tools.RegistrationOptions{PlanAllowed: true, CoordinatorAllowed: true})
	r.RegisterWithOptions(e.references, plan)
	r.RegisterWithOptions(e.evidence, plan)
	diffTool := diff.NewTool()
	r.RegisterWithOptions(diffTool, tools.RegistrationOptions{PlanAllowed: true, Preview: diffTool.PreviewContext, DelegationAllowed: true})
	r.RegisterWithOptions(e.index, plan)
	for _, t := range e.lsp.Tools() {
		options := tools.RegistrationOptions{DelegationAllowed: true}
		switch t.Name() {
		case "lsp_definition", "lsp_references", "lsp_hover", "lsp_diagnostics":
			options.PlanAllowed = true
		}
		r.RegisterWithOptions(t, options)
	}
}

// SetMediaModels updates the three configuration-dependent entries. A host
// replacement must keep its own permissions, never those of the builtin.
func (e *Toolbox) SetMediaModels(generation []config.ImageGenConfig, understanding []config.ImageUnderstandConfig) {
	r := e.Registry
	gen, _ := r.Lookup("image_gen")
	if gen.Tool == nil || gen.Tool == e.imageGen && gen.DelegationAllowed {
		e.imageGen.SetModels(generation)
		if len(generation) == 0 {
			r.Unregister("image_gen")
		} else if gen.Tool == nil {
			r.RegisterWithOptions(e.imageGen, tools.RegistrationOptions{DelegationAllowed: true})
		}
	}

	vision, _ := r.Lookup("image_understand")
	if vision.Tool == nil || vision.Tool == e.imageUnderstand && vision.DelegationAllowed && vision.PermissionPlan != nil {
		if len(understanding) == 0 {
			e.imageUnderstand = nil
			r.Unregister("image_understand")
		} else if vision.Tool == nil || !e.imageUnderstand.MatchesModels(understanding) {
			e.imageUnderstand = media.NewImageUnderstandTool(understanding)
			r.RegisterWithOptions(e.imageUnderstand, tools.RegistrationOptions{PermissionPlan: e.imageUnderstand.PermissionPlan, DelegationAllowed: true})
		}
	}
	e.syncReader()
}

func (e *Toolbox) syncReader() {
	reader, _ := e.Registry.Lookup("read")
	unavailable := !e.Registry.Has("image_understand")
	if reader.Tool != nil && (reader.Tool != e.reader || !reader.DelegationAllowed || e.reader.ImageUnderstandingUnavailable == unavailable) {
		return
	}
	e.reader = &read.ReadTool{ImageUnderstandingUnavailable: unavailable}
	if reader.Tool == nil {
		reader.RegistrationOptions = tools.RegistrationOptions{PlanAllowed: true, DelegationAllowed: true, CoordinatorAllowed: true}
	}
	reader.Tool = e.reader
	e.Registry.RegisterEntry(reader)
}
