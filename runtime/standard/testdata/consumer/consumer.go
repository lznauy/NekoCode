// Compile from an independent module so Go enforces the SDK's internal boundaries.
package consumer

import (
	"context"

	"nekocode/agent/subagent"
	"nekocode/extension"
	"nekocode/protocol"
	rt "nekocode/runtime"
	"nekocode/runtime/standard"
	"nekocode/tools/executor"
	"nekocode/tools/permission"
)

// An external command host needs only the public extension and protocol types.
type commandHost struct{}

func (commandHost) RegisterInfo(string, string, func(context.Context, string) string)               {}
func (commandHost) RegisterLocalInfo(string, string, func(context.Context, string) string)          {}
func (commandHost) RegisterHiddenInfo(string, string, func(context.Context, string) string)         {}
func (commandHost) RegisterMenu(string, func(context.Context, string) (protocol.CommandMenu, bool)) {}
func (commandHost) RegisterSkills([]string, func(string) (string, bool))                            {}

func registerCommands(m *extension.Manager) { m.RegisterCommands(commandHost{}) }

var (
	_ func(*standard.Bot) permission.Mode                           = (*standard.Bot).PermissionMode
	_ func(*standard.Bot, permission.Mode) bool                     = (*standard.Bot).SetPermissionMode
	_ func(*rt.Runtime, string, *string) (rt.ModelSelection, error) = (*rt.Runtime).SelectSessionModel
	_ func() (*rt.Runtime, error)                                   = standard.New
	_ func(string) (*rt.Runtime, error)                             = standard.NewWithRole
	_ func(string) (*standard.Bot, error)                           = standard.NewBotAt
	_ func(*standard.Bot) (*rt.Runtime, error)                      = standard.WithBot
	_ func(*standard.Bot) *rt.Runtime                               = standard.FromBot
	_ func() (*standard.Config, error)                              = standard.LoadConfig
	_ func(standard.Config) []rt.ModelOption                        = standard.ConfiguredModels
)

func workerOptions(parent *executor.Executor) subagent.RunConfig {
	return subagent.RunConfig{ConfigurePermissions: parent.ChildPermissions()}
}

func options() []rt.ModelOption {
	return standard.ConfiguredModels(standard.Config{Providers: []standard.ProviderConfig{
		{Name: "demo", Models: []standard.ModelDefinition{{Model: "demo"}}},
	}})
}

// An external host can select both session preferences in a single call.
func sessionModels(bot *standard.Bot) rt.ModelsServices {
	return rt.ModelsServices{
		SelectSessionModel: func(name string, effort *string) (rt.ModelSelection, error) {
			model, err := bot.SelectSessionModel(name, effort)
			return rt.ModelSelection{Provider: model.Provider, Model: model.Model, ReasoningEffort: model.ReasoningEffort}, err
		},
	}
}

// Custom runners can expose the same paginated process inspection as the standard bot.
func shellInspection(bot *standard.Bot) rt.ToolsServices {
	return rt.ToolsServices{ShellProcessPage: bot.ShellProcessPage, StopShellProcess: bot.StopShellProcess}
}
