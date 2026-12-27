// Package standard assembles NekoCode's standard runtime with the default bot,
// event recording and bundled connectors.
package standard

import (
	"errors"
	"fmt"

	"nekocode/adapter/connect/feishu"
	"nekocode/adapter/connect/qqbot"
	"nekocode/adapter/connect/telegram"
	"nekocode/adapter/connect/wecom"
	"nekocode/internal/app"
	"nekocode/internal/config"
	controlruntime "nekocode/runtime"
	"nekocode/tools/deliver"
)

// Bot is the application instance accepted by WithBot and FromBot.
type Bot = app.Bot

// Config is the application configuration projected by ConfiguredModels.
type Config = config.Config
type ProviderConfig = config.ProviderConfig
type ModelDefinition = config.ModelDefinition

// NewBotAt creates a bot pinned to cwd without changing the process directory.
func NewBotAt(cwd string) (*Bot, error) { return app.NewAt(cwd) }

// LoadConfig reads the standard configuration without starting a runtime.
func LoadConfig() (*Config, error) { return config.Load() }

// Options configures construction of the standard runtime.
type Options struct {
	RolePath      string
	ReadOnlyRoots []string
}

// New constructs the standard application runtime.
func New() (*controlruntime.Runtime, error) {
	return NewWithRole("")
}

func NewWithRole(path string) (*controlruntime.Runtime, error) {
	return fromApplication(app.NewWithRole(path))
}

func NewWithOptions(opts Options) (*controlruntime.Runtime, error) {
	return fromApplication(app.NewWithOptions(app.Options{
		RolePath:      opts.RolePath,
		ReadOnlyRoots: opts.ReadOnlyRoots,
	}))
}

func fromApplication(bot *Bot, err error) (*controlruntime.Runtime, error) {
	if err != nil {
		return nil, fmt.Errorf("standard runtime: %w", err)
	}
	return WithBot(bot)
}

// WithBot takes ownership of an initialized bot and wires the standard services.
func WithBot(standardBot *Bot) (*controlruntime.Runtime, error) {
	rt := FromBot(standardBot)
	// The deliver_file tool bridges model → IM chats through the runtime's
	// connector manager; the bot itself stays connector-agnostic.
	standardBot.RegisterExtraTools(deliver.NewTool(rt))
	if err := rt.EnableDefaultEventRecording(); err != nil {
		return nil, errors.Join(fmt.Errorf("standard runtime: %w", err), rt.Close())
	}
	rt.RegisterConnector("telegram", func(runtime controlruntime.ConnectorRuntime) controlruntime.Connector {
		return telegram.New(runtime)
	})
	rt.RegisterConnector("feishu", func(runtime controlruntime.ConnectorRuntime) controlruntime.Connector {
		return feishu.New(runtime)
	})
	rt.RegisterConnector("qqbot", func(runtime controlruntime.ConnectorRuntime) controlruntime.Connector {
		return qqbot.New(runtime)
	})
	rt.RegisterConnector("wecom", func(runtime controlruntime.ConnectorRuntime) controlruntime.Connector {
		return wecom.New(runtime)
	})
	return rt, nil
}

// FromBot creates a runtime around an existing standard bot without enabling
// event recording or registering bundled connectors.
func FromBot(standardBot *Bot) *controlruntime.Runtime {
	if standardBot == nil {
		panic("runtime/standard: nil bot")
	}
	a := &adapter{bot: standardBot}
	rt := controlruntime.New(a, a.services())
	a.wireTaskLister(rt)
	// Background MCP authorization outcomes surface as system messages in
	// every transport, not only where the user happened to run /mcp-login.
	standardBot.SetMCPAuthNotifier(func(server, text string) { rt.NotifyFrom(controlruntime.SourceRef{Kind: "mcp", ID: server}, text) })
	return rt
}
