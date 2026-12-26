package commandpanel

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
	"nekocode/tui/components"
	"nekocode/tui/internal/taskpanel"
)

type SessionDeleter interface {
	DeleteSession(string) error
}

type SideQuestionRuntime interface {
	PrepareSideQuestion(string, string) (func(context.Context) (string, error), error)
}

type SessionRenamer interface{ RenameSession(string, string) error }

func SessionMenuInput(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), "/sessions")
}

type ActivitySource interface {
	CurrentSessionID() string
	SessionActivityReader() api.SessionActivityReader
}

type MenuSource interface {
	taskpanel.Runtime
	// Unscoped lookup is for passive command name completion only.
	CommandMenu(context.Context, string) (controlruntime.CommandMenu, bool)
	CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool)
}

type Directory struct {
	Picker
	CheckedAgent     *Model
	stop             *stopMenuQuery
	RefreshScheduled bool
}

// The page, owner and navigation stack belong to a single open picker.
// Editing the draft or switching to Ctrl+O discards all three together.
type Picker struct {
	Page, Session string
	Back          []string
	Pending, Mode bool
}

func (d *Directory) Close(suggestions *components.Suggestions) {
	d.stop = nil
	d.Picker = Picker{}
	suggestions.Hide()
}

func (d *Directory) CancelStopQuery() { d.stop = nil }

func (d *Directory) menu(source MenuSource, lang i18n.Language, owner string, runtimeMenu controlruntime.CommandMenu, prefix string) controlruntime.CommandMenu {
	items := slices.Clone(runtimeMenu.Items)
	for i := range items {
		switch items[i].Value {
		case "/new", "/fork", "/context", "/compact", "/export":
			items[i].Submit = true
		}
	}
	add := func(value string, submit bool) {
		items = append(items, controlruntime.CommandMenuItem{Value: value, Label: value, Description: Description(lang, value), Submit: submit})
	}
	add("/language", false)
	if _, ok := source.(SideQuestionRuntime); ok {
		add("/btw", false)
	}
	if reader, ok := source.(ActivitySource); ok && reader.SessionActivityReader() != nil {
		add("/turns", true)
	}
	observer := taskpanel.CanObserve(source)
	if observer {
		add("/tasks", true)
	}
	// The task browser already provides per-task controls and an interactive inbox.
	if _, ok := source.(taskpanel.DemandController); ok && !observer {
		add("/inbox", true)
	}
	if _, ok := source.(taskpanel.BackgroundController); ok && strings.HasPrefix("/tasks-stop", prefix) {
		if owner != "" && (d.stop == nil || d.stop.session != owner) {
			d.stop = &stopMenuQuery{session: owner}
		}
		if d.stop != nil && d.stop.session == owner && d.stop.available {
			add("/tasks-stop", true)
		}
	}
	runtimeMenu.Items = items
	runtimeMenu.Title = lang.Text("命令目录", "Commands")
	return runtimeMenu
}

func (d *Directory) Complete(source MenuSource, owner, value string, suggestions *components.Suggestions) {
	lang := suggestions.Language
	// Draft edits (including asynchronous paste) return focus to the input.
	d.Picker = Picker{}
	prefix := ""
	if strings.HasPrefix(value, "/") {
		prefix = "/"
	} else if strings.HasPrefix(value, "$") {
		prefix = "$"
	}
	if prefix == "" || source.CurrentSessionID() != owner {
		d.Close(suggestions)
		return
	}
	if strings.HasPrefix(value, "/im ") {
		prefix = "/im"
	}
	// Don't queue each keystroke behind session changes or configuration I/O.
	// Opening a menu and executing a choice still require the displayed ID.
	menu, ok := source.CommandMenu(i18n.WithLanguage(context.Background(), lang), prefix)
	if source.CurrentSessionID() != owner {
		d.Close(suggestions)
		return
	}
	if prefix == "/" {
		menu = d.menu(source, lang, owner, menu, value)
		ok = true
	}
	if !ok {
		d.Close(suggestions)
		return
	}
	menu = Localize(lang, prefix, menu)
	suggestions.Refresh(value, menu.Items)
}

// A refresh keeps the selection and scroll position of the open picker.
func (d *Directory) Load(source MenuSource, owner, input string, refresh bool, suggestions *components.Suggestions) (handled bool, notice string) {
	lang := suggestions.Language
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "/") && !strings.HasPrefix(input, "$") {
		return false, ""
	}
	name, _ := slash.CutWord(input)
	if name == "/btw" || name == "/background" || input == "/inbox" || input == "/tasks" || input == "/turns" {
		return false, ""
	}
	lookup := input
	if strings.EqualFold(input, "/help") {
		lookup = "/"
	}
	var menu controlruntime.CommandMenu
	ok := true
	ctx := i18n.WithLanguage(context.Background(), lang)
	switch {
	case strings.EqualFold(lookup, "/language"):
		menu = languageMenu(lang)
	case lookup == "/":
		if !refresh {
			d.stop = nil
		}
		menu, _ = source.CommandMenuIfCurrent(ctx, owner, "/")
	default:
		menu, ok = source.CommandMenuIfCurrent(ctx, owner, lookup)
	}
	if owner != source.CurrentSessionID() {
		d.Close(suggestions)
		if refresh {
			return false, ""
		}
		return true, lang.Text("会话已切换，命令已保留在输入框中。", "Session changed. The command is still in the input box.")
	}
	if !ok {
		return false, ""
	}
	if lookup == "/" {
		menu = d.menu(source, lang, owner, menu, "/")
	}
	menu = Localize(lang, lookup, menu)

	d.Picker = Picker{Page: input, Session: owner, Pending: menu.Pending, Back: d.Back}
	if refresh {
		suggestions.RefreshMenu(menu.Title, menu.Empty, menu.Items)
	} else {
		suggestions.OpenMenu(menu.Title, menu.Empty, menu.Items)
	}
	if SessionMenuInput(input) {
		var hints []string
		if _, ok := source.(SessionRenamer); ok {
			hints = append(hints, lang.Text("r 命名", "r tag"))
		}
		if _, ok := source.(SessionDeleter); ok {
			hints = append(hints, lang.Text("d 删除", "d delete"))
		}
		suggestions.SetActionHint(strings.Join(hints, "  "))
	}

	if refresh {
		return true, ""
	}
	if lookup == "/a2a" && d.CheckedAgent != nil {
		suggestions.SelectValue(d.CheckedAgent.Selection)
		suggestions.SetSelectedDetail(d.CheckedAgent.Selection, d.CheckedAgent.Content)
	} else {
		d.CheckedAgent = nil
	}
	if strings.EqualFold(lookup, "/model") {
		for _, item := range menu.Items {
			if item.Current {
				suggestions.SelectValue(item.Value)
				break
			}
		}
	}
	suggestions.SetBrowser(menu.BrowseRoot, menu.BrowseRoot != "" && !strings.EqualFold(input, menu.BrowseRoot))

	return true, ""
}

// Browsing never replaces the composer with the selected row or submits a turn.
func (d *Directory) BrowseKey(key string, input *components.Input, suggestions *components.Suggestions, open func(string) bool) {
	root := suggestions.BrowseRoot()
	switch key {
	case "up", "shift+tab":
		suggestions.Cycle(-1)
	case "down", "tab":
		suggestions.Cycle(1)
	case "enter":
		if item, ok := suggestions.Selected(); ok && item.Value != "" {
			open(item.Value)
		}
	case "ctrl+c", "esc", "left":
		if key != "ctrl+c" && !strings.EqualFold(d.Page, root) {
			previous := d.Page
			if open(root) {
				suggestions.SelectValue(previous)
				return
			}
		}
		if len(d.Back) > 0 && key != "ctrl+c" && d.Dismiss(input, suggestions, open) {
			return
		}
		d.Close(suggestions)
		if len(input.ImageAttachments()) == 0 {
			input.Clear()
		}
	}
}

func (d *Directory) Dismiss(input *components.Input, suggestions *components.Suggestions, open func(string) bool) bool {
	if !suggestions.Visible() {
		return false
	}
	if suggestions.IsMenu() && len(d.Back) > 0 && len(input.ImageAttachments()) == 0 {
		last := len(d.Back) - 1
		parent := d.Back[last]
		d.Back = d.Back[:last]
		input.SetValue(parent)
		input.SetCursorEnd()
		open(parent)
		return true
	}
	// Directly typed subcommands and reopened result panels have no navigation stack.
	if suggestions.IsMenu() && len(input.ImageAttachments()) == 0 {
		if strings.HasPrefix(d.Page, "/im ") {
			parent := strings.TrimSpace(d.Page[:strings.LastIndexFunc(d.Page, unicode.IsSpace)])
			if open(parent) {
				input.SetValue(parent)
				input.SetCursorEnd()
				return true
			}
		}
	}
	if suggestions.IsMenu() && CanOpenResultMenu(input, d.Page) {
		input.Clear()
	}
	d.Close(suggestions)
	return true
}

func languageMenu(lang i18n.Language) api.CommandMenu {
	return api.CommandMenu{
		Title: lang.Text("界面语言", "Interface language"),
		Items: []api.CommandMenuItem{
			{Value: "/language en", Label: "English", Current: lang != i18n.Chinese, Submit: true},
			{Value: "/language zh", Label: "简体中文", Current: lang == i18n.Chinese, Submit: true},
		},
	}
}

// Menu feedback may arrive while another draft owns the composer.
func CanOpenResultMenu(input *components.Input, command string) bool {
	return len(input.ImageAttachments()) == 0 && (input.Value() == "" || strings.TrimSpace(input.Value()) == strings.TrimSpace(command))
}
