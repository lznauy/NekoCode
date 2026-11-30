package main

import (
	"context"
	"embed"
	"log"
	"nekocode/bot/modelcatalog"
	utilfs "nekocode/util/fs"

	"nekocode/interaction/gui/app"
	controlruntime "nekocode/runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:interaction/gui/web/dist
var assets embed.FS

// App keeps the Wails binding package stable as go/main/App while delegating
// the GUI implementation to the interaction GUI app package.
type App struct {
	impl *app.App
}

func NewApp() (*App, error) {
	impl, err := app.NewApp()
	if err != nil {
		return nil, err
	}
	return &App{impl: impl}, nil
}

func (a *App) Startup(ctx context.Context) {
	a.impl.Startup(ctx)
}

func (a *App) Shutdown(ctx context.Context) {
	a.impl.Shutdown(ctx)
}

func (a *App) DomReady(ctx context.Context) {
	a.impl.DomReady(ctx)
}

func (a *App) SendMessageIfCurrent(input string, images []controlruntime.ImageAttachment, sessionID, submissionID string) error {
	return a.impl.SendMessageIfCurrent(input, images, sessionID, submissionID)
}

func (a *App) SaveClipboardImage(dataURL string) (string, error) {
	return a.impl.SaveClipboardImage(dataURL)
}

func (a *App) DeleteClipboardImage(path string) error {
	return a.impl.DeleteClipboardImage(path)
}

func (a *App) CommandMenu(input string) *controlruntime.CommandMenu {
	return a.impl.CommandMenu(input)
}

func (a *App) CommandMenuIfCurrent(input, sessionID string) *controlruntime.CommandMenu {
	return a.impl.CommandMenuIfCurrent(input, sessionID)
}

func (a *App) Abort() error {
	return a.impl.Abort()
}

func (a *App) CurrentModel() string {
	return a.impl.CurrentModel()
}

func (a *App) SwitchModel(name string) (string, error) {
	return a.impl.SwitchModel(name)
}

func (a *App) ContextSnapshot() controlruntime.ContextSnapshot {
	return a.impl.ContextSnapshot()
}

func (a *App) SelectSkill(name string) error {
	return a.impl.SelectSkill(name)
}

func (a *App) ClearSelectedSkill() error {
	return a.impl.ClearSelectedSkill()
}

func (a *App) SetSelectedSkillIfCurrent(sessionID, name string) error {
	return a.impl.SetSelectedSkillIfCurrent(sessionID, name)
}

func (a *App) GetConfig() controlruntime.ConfigView {
	return a.impl.GetConfig()
}

func (a *App) ResolveModelProfile(model controlruntime.ModelSpec) controlruntime.ModelProfile {
	return a.impl.ResolveModelProfile(model)
}

func (a *App) SaveConfig(draft, base controlruntime.ConfigView) (controlruntime.ConfigView, error) {
	return a.impl.SaveConfig(draft, base)
}

func (a *App) MCPAuthorizationAction(name, action, revision string) error {
	return a.impl.MCPAuthorizationAction(name, action, revision)
}

func (a *App) GetSkillManagement() controlruntime.SkillManagementView {
	return a.impl.GetSkillManagement()
}

func (a *App) RefreshSkillManagement() (controlruntime.SkillManagementView, error) {
	return a.impl.RefreshSkillManagement()
}

func (a *App) ListSessions() []controlruntime.SessionMeta {
	return a.impl.ListSessions()
}

func (a *App) CurrentSessionID() string { return a.impl.CurrentSessionID() }

func (a *App) CurrentSessionHistory() (map[string]any, error) { return a.impl.CurrentSessionHistory() }

func (a *App) NewSession() (controlruntime.SessionMeta, error) {
	return a.impl.NewSession()
}

func (a *App) SelectSession(id string, initial bool) ([]controlruntime.DisplayMessage, error) {
	return a.impl.SelectSession(id, initial)
}

func (a *App) DeleteSession(id string) error {
	return a.impl.DeleteSession(id)
}

func (a *App) ReadImageBase64(path string) (string, error) {
	return a.impl.ReadImageBase64(path)
}

func (a *App) ReplyConfirm(id string, ok bool) error {
	return a.impl.ReplyConfirm(id, ok)
}

func (a *App) ReplyConfirmDecision(id string, ok bool, remember bool) error {
	return a.impl.ReplyConfirmDecision(id, ok, remember)
}

func (a *App) ReplyQuestion(id string, answersJSON string, rejected bool) error {
	return a.impl.ReplyQuestion(id, answersJSON, rejected)
}

func main() {
	if _, err := utilfs.UserHomeDir(); err != nil {
		log.Fatal(err)
	}
	catalogCtx, cancelCatalog := context.WithCancel(context.Background())
	defer cancelCatalog()
	modelcatalog.RefreshInBackground(catalogCtx)
	app, err := NewApp()
	if err != nil {
		log.Fatal(err)
	}

	err = wails.Run(&options.App{
		Title:     "NekoCode",
		Width:     960,
		Height:    720,
		MinWidth:  480,
		MinHeight: 360,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  app.Startup,
		OnShutdown: app.Shutdown,
		OnDomReady: app.DomReady,
		Bind:       []any{app},
	})

	if err != nil {
		log.Fatal(err)
	}
}
