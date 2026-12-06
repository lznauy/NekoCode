package connect

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

const (
	commandMenuTTL  = 5 * time.Minute
	maxCommandMenus = 64
	menuPageSize    = 8
)

// MenuChoice is one transport-ready command choice. Token is deliberately
// short and opaque so chat callbacks never need to carry a command, path, or
// connector-specific payload limit.
type MenuChoice struct {
	Token       string
	Label       string
	Description string
	Group       string // adjacent actions for the same menu row
}

type MenuPrompt struct {
	Title   string
	Empty   string
	Choices []MenuChoice
}

func (p *MenuPrompt) Rows() [][]MenuChoice {
	var rows [][]MenuChoice
	for _, choice := range p.Choices {
		if n := len(rows); n > 0 && choice.Group != "" && rows[n-1][0].Group == choice.Group {
			rows[n-1] = append(rows[n-1], choice)
		} else {
			rows = append(rows, []MenuChoice{choice})
		}
	}
	return rows
}

// MenuResult describes the one action a connector should take after command
// menu handling. At most one of Prompt, Command, and Message is populated.
type MenuResult struct {
	session string
	Prompt  *MenuPrompt
	Command string
	Message string
	Handled bool
}

type pendingCommandMenu struct {
	session string
	scope   string
	title   string
	empty   string
	created time.Time
	expires time.Time
	items   []protocol.CommandMenuItem
}

type menuPosition struct {
	id   string
	page int
}

// CommandMenus is the bounded, shared callback state used by stateless chat
// transports. Runtime menu discovery remains stateless; only presentation
// tokens and numeric replies live here.
type CommandMenus struct {
	mu         sync.Mutex
	generation uint64
	pending    map[string]pendingCommandMenu
	latest     map[string]menuPosition
}

func NewCommandMenus() *CommandMenus {
	return &CommandMenus{pending: make(map[string]pendingCommandMenu), latest: make(map[string]menuPosition)}
}

// Clear drops all pending menu callbacks when a connector identity changes.
func (m *CommandMenus) Clear() {
	m.mu.Lock()
	m.generation++
	clear(m.pending)
	clear(m.latest)
	m.mu.Unlock()
}

// HandleText opens a menu for a command or resolves a numeric reply to the
// most recent menu in this conversation. Non-menu text is left untouched.
func (m *CommandMenus) HandleText(ctx context.Context, rt controlruntime.ConnectorRuntime, scope, text string) MenuResult {
	text = strings.TrimSpace(text)
	if rt == nil || ctx.Err() != nil {
		return MenuResult{Handled: true}
	}
	session := rt.CurrentSessionID()
	if index, err := strconv.Atoi(text); err == nil {
		if token, message := m.numericToken(scope, index, session); token != "" {
			return m.Select(ctx, rt, scope, token)
		} else if message != "" {
			return MenuResult{Handled: true, Message: message}
		}
	}
	if !strings.HasPrefix(text, "/") {
		return MenuResult{session: session}
	}
	if text == "/help" {
		text = "/"
	}
	m.mu.Lock()
	id := m.beginQueryLocked(scope)
	generation := m.generation
	m.mu.Unlock()
	return m.query(ctx, rt, scope, id, text, false, generation, session)
}

// Select resolves one callback token and either opens the next menu or returns
// the complete command that should be submitted through the normal run path.
func (m *CommandMenus) Select(ctx context.Context, rt controlruntime.ConnectorRuntime, scope, token string) MenuResult {
	if rt == nil || ctx.Err() != nil {
		return MenuResult{Handled: true}
	}
	current := rt.CurrentSessionID()
	if strings.HasPrefix(token, "cmdp:") {
		prompt, ok := m.page(scope, token, current)
		if !ok {
			return MenuResult{Handled: true, Message: "菜单已失效，请重新打开命令。"}
		}
		return MenuResult{Handled: true, Prompt: prompt}
	}
	item, id, session, ok := m.resolve(scope, token, current)
	if !ok {
		return MenuResult{Handled: true, Message: "菜单已失效，请重新打开命令。"}
	}
	if item.Submit {
		return MenuResult{Handled: true, Command: item.Value, session: session}
	}
	return m.query(ctx, rt, scope, id, item.Value, true, 0, session)
}

// Reserve the conversation before discovery. The runtime can block on disk
// while a newer message, another callback, or a disconnect supersedes it.
func (m *CommandMenus) beginQueryLocked(scope string) string {
	now := time.Now()
	m.cleanupLocked(now)
	delete(m.pending, m.latest[scope].id)
	m.makeRoomLocked()
	// Old cards remain visible after connector and process restarts.
	id := rand.Text()
	m.pending[id] = pendingCommandMenu{scope: scope, created: now, expires: now.Add(commandMenuTTL)}
	m.latest[scope] = menuPosition{id: id}
	return id
}

func (m *CommandMenus) query(ctx context.Context, rt controlruntime.ConnectorRuntime, scope, id, input string, nested bool, generation uint64, session string) MenuResult {
	menu, ok := rt.CommandMenuIfCurrent(ctx, session, input)
	changed := session != rt.CurrentSessionID()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(time.Now())
	if m.latest[scope].id != id {
		// A directly typed non-menu command still belongs to its sender.
		// A disconnect revokes it; another menu arriving does not.
		return MenuResult{Handled: ok || nested || changed || ctx.Err() != nil || generation != m.generation, session: session}
	}
	if !ok || changed || ctx.Err() != nil {
		delete(m.pending, id)
		delete(m.latest, scope)
		if ctx.Err() != nil {
			return MenuResult{Handled: true}
		}
		if changed {
			return MenuResult{Handled: true, Message: "会话已切换，请确认当前会话后重新发送命令。"}
		}
		if nested {
			return MenuResult{Handled: true, Message: "请发送 " + input + " 并补充所需参数。"}
		}
		return MenuResult{session: session}
	}
	if menu.BrowseRoot != "" && len(menu.Items) > 0 && menu.Items[0].Value == "" {
		// Chat transports display informational rows as text, without callbacks.
		var body strings.Builder
		body.WriteString(menu.Title)
		for _, row := range menu.Items {
			fmt.Fprintf(&body, "\n%s  %s", row.Label, row.Description)
		}
		delete(m.pending, id)
		delete(m.latest, scope)
		return MenuResult{Handled: true, Message: body.String()}
	}
	state := m.pending[id]
	state.title, state.empty, state.session = menu.Title, menu.Empty, session
	state.items = slices.Clone(menu.Items)
	for i := range state.items {
		state.items[i].Actions = slices.Clone(state.items[i].Actions)
	}
	m.pending[id] = state
	return MenuResult{Prompt: m.promptLocked(id, 0), Handled: true}
}

func (m *CommandMenus) promptLocked(id string, page int) *MenuPrompt {
	menu := m.pending[id]
	pages := max(1, (len(menu.items)+menuPageSize-1)/menuPageSize)
	page = min(max(page, 0), pages-1)
	start := page * menuPageSize
	end := min(start+menuPageSize, len(menu.items))
	choices := make([]MenuChoice, 0, end-start+2)
	for i := start; i < end; i++ {
		item := menu.items[i]
		token := "cmd:" + id + ":" + strconv.Itoa(i)
		if len(item.Actions) != 0 {
			for j, action := range item.Actions {
				choice := MenuChoice{Token: token + ":" + strconv.Itoa(j), Label: action.Label, Group: token}
				if j == 0 {
					choice.Label += " · " + item.Label
					if item.Tag != "" {
						choice.Label += " · " + item.Tag
					}
					choice.Description = item.Description
				}
				choices = append(choices, choice)
			}
			continue
		}
		label := item.Label
		if label == "" {
			label = item.Value
		}
		choices = append(choices, MenuChoice{
			Token: token, Label: label, Description: item.Description,
		})
	}
	if page > 0 {
		choices = append(choices, MenuChoice{Token: "cmdp:" + id + ":" + strconv.Itoa(page-1), Label: "← Previous"})
	}
	if page+1 < pages {
		choices = append(choices, MenuChoice{Token: "cmdp:" + id + ":" + strconv.Itoa(page+1), Label: "Next →"})
	}
	title := menu.title
	if strings.TrimSpace(title) == "" {
		title = "Commands"
	}
	if pages > 1 {
		title = fmt.Sprintf("%s · %d/%d", title, page+1, pages)
	}
	return &MenuPrompt{Title: title, Empty: menu.empty, Choices: choices}
}

func (m *CommandMenus) numericToken(scope string, index int, session string) (token, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(time.Now())
	position, ok := m.latest[scope]
	if !ok || len(m.pending[position.id].items) == 0 {
		return "", ""
	}
	if _, ok := m.menuForSessionLocked(scope, position.id, session); !ok {
		return "", "菜单已失效，请重新打开命令。"
	}
	prompt := m.promptLocked(position.id, position.page)
	if index < 1 || index > len(prompt.Choices) {
		return "", "请输入菜单中的有效序号。"
	}
	return prompt.Choices[index-1].Token, ""
}

func (m *CommandMenus) page(scope, token string, current string) (*MenuPrompt, bool) {
	parts := strings.Split(token, ":")
	if len(parts) != 3 || parts[0] != "cmdp" {
		return nil, false
	}
	page, err := strconv.Atoi(parts[2])
	if err != nil || page < 0 {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(time.Now())
	menu, ok := m.menuForSessionLocked(scope, parts[1], current)
	if !ok || page > max(0, len(menu.items)-1)/menuPageSize {
		return nil, false
	}
	// Text pagination sends a new card. Invalidate the old card's action
	// and navigation buttons even if the user later returns to its page.
	delete(m.pending, parts[1])
	id := rand.Text()
	m.pending[id] = menu
	m.latest[scope] = menuPosition{id: id, page: page}
	return m.promptLocked(id, page), true
}

func (m *CommandMenus) resolve(scope, token string, current string) (protocol.CommandMenuItem, string, string, bool) {
	parts := strings.Split(token, ":")
	if (len(parts) != 3 && len(parts) != 4) || parts[0] != "cmd" {
		return protocol.CommandMenuItem{}, "", "", false
	}
	index, err := strconv.Atoi(parts[2])
	if err != nil {
		return protocol.CommandMenuItem{}, "", "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanupLocked(time.Now())
	menu, ok := m.menuForSessionLocked(scope, parts[1], current)
	if !ok || index < 0 || index >= len(menu.items) {
		return protocol.CommandMenuItem{}, "", "", false
	}
	item := menu.items[index]
	if len(parts) == 4 {
		action, err := strconv.Atoi(parts[3])
		if err != nil || action < 0 || action >= len(item.Actions) {
			return protocol.CommandMenuItem{}, "", "", false
		}
		item = item.Actions[action].Item()
	}
	if item.Submit {
		delete(m.pending, parts[1])
		delete(m.latest, scope)
		return item, "", menu.session, true
	}
	return item, m.beginQueryLocked(scope), menu.session, true
}

func (m *CommandMenus) menuForSessionLocked(scope, id string, current string) (pendingCommandMenu, bool) {
	menu, ok := m.pending[id]
	if !ok || menu.scope != scope {
		return pendingCommandMenu{}, false
	}
	if menu.session != current {
		delete(m.pending, id)
		delete(m.latest, scope)
		return pendingCommandMenu{}, false
	}
	return menu, true
}

// PrepareCommand executes a local menu choice or returns its foreground
// admission so transports can install their event route when the run starts.
func (r MenuResult) PrepareCommand(ctx context.Context, rt controlruntime.ConnectorRuntime, input controlruntime.Input) (string, func() (controlruntime.RunID, error), error) {
	input.Text = r.Command
	out, start, err := r.PrepareInput(ctx, rt, r.Command)
	if err != nil || start == nil {
		return out, nil, err
	}
	return "", func() (controlruntime.RunID, error) { return start(input) }, nil
}

// PrepareInput runs local commands before attachment downloads. A foreground
// submission checks the same session again once its complete input is ready.
func (r MenuResult) PrepareInput(ctx context.Context, rt controlruntime.ConnectorRuntime, text string) (string, func(controlruntime.Input) (controlruntime.RunID, error), error) {
	out, status, err := rt.ExecuteInteractiveCommandIfCurrent(ctx, r.session, text)
	if err != nil || status == controlruntime.LocalCommandExecuted {
		return out, nil, err
	}
	return "", func(input controlruntime.Input) (controlruntime.RunID, error) {
		return rt.StartConnectorRun(controlruntime.WithDetachedRun(ctx), r.session, input)
	}, nil
}

func (r MenuResult) Submit(ctx context.Context, rt controlruntime.ConnectorRuntime, input controlruntime.Input) (output string, local bool, err error) {
	output, start, err := r.PrepareCommand(ctx, rt, input)
	if err != nil || start == nil {
		return output, start == nil && err == nil, err
	}
	_, err = start()
	return "", false, err
}

func (m *CommandMenus) cleanupLocked(now time.Time) {
	for id, menu := range m.pending {
		if !now.Before(menu.expires) {
			delete(m.pending, id)
			if m.latest[menu.scope].id == id {
				delete(m.latest, menu.scope)
			}
		}
	}
}

func (m *CommandMenus) makeRoomLocked() {
	if len(m.pending) < maxCommandMenus {
		return
	}
	ids := make([]string, 0, len(m.pending))
	for id := range m.pending {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return m.pending[ids[i]].created.Before(m.pending[ids[j]].created) })
	for len(m.pending) >= maxCommandMenus && len(ids) > 0 {
		id := ids[0]
		ids = ids[1:]
		menu := m.pending[id]
		delete(m.pending, id)
		if m.latest[menu.scope].id == id {
			delete(m.latest, menu.scope)
		}
	}
}

type connectorMenuAction struct {
	name        string
	description string
	input       bool
	profiles    bool
	choices     []string
}

var connectorMenuTitles = map[string]string{
	"telegram": "Telegram",
	"feishu":   "Feishu",
	"wecom":    "WeCom",
	"qqbot":    "QQBot",
}

var connectorMenuActions = map[string][]connectorMenuAction{
	"telegram": {
		{name: "connect", description: "Connect using the active profile"},
		{name: "add", description: "Add a bot: [name] <bot-token>", input: true},
		{name: "token", description: "Add a bot: [name] <bot-token>", input: true},
		{name: "profiles", description: "List bot profiles"},
		{name: "list", description: "List bot profiles"},
		{name: "use", description: "Switch active profile", profiles: true},
		{name: "pair", description: "Pair a profile (active by default)", profiles: true},
		{name: "unpair", description: "Unpair a profile (active by default)", profiles: true},
		{name: "remove", description: "Remove a profile", profiles: true},
		{name: "delete", description: "Remove a profile", profiles: true},
		{name: "reset", description: "Reset Telegram configuration"},
		{name: "status", description: "Show connector status"},
		{name: "disconnect", description: "Stop the connector"},
		{name: "stop", description: "Stop the connector"},
	},
	"feishu": {
		{name: "connect", description: "Connect using saved configuration"},
		{name: "add", description: "Save app credentials: <app-id> <app-secret>", input: true},
		{name: "pair", description: "Pair your Feishu account"},
		{name: "unpair", description: "Unpair your Feishu account"},
		{name: "reset", description: "Reset Feishu configuration"},
		{name: "status", description: "Show connector status"},
		{name: "disconnect", description: "Stop the connector"},
		{name: "stop", description: "Stop the connector"},
	},
	"wecom": {
		{name: "connect", description: "Connect using saved configuration"},
		{name: "add", description: "Save bot credentials: <bot-id> <secret>", input: true},
		{name: "pair", description: "Pair your WeCom account"},
		{name: "unpair", description: "Unpair your WeCom account"},
		{name: "reset", description: "Reset WeCom configuration"},
		{name: "start", description: "Start the connector"},
		{name: "status", description: "Show connector status"},
		{name: "disconnect", description: "Stop the connector"},
		{name: "stop", description: "Stop the connector"},
	},
	"qqbot": {
		{name: "add", description: "Save app credentials: <appid> <appsecret>", input: true},
		{name: "reset", description: "Reset QQBot credentials and settings"},
		{name: "sandbox", description: "Select sandbox or production", choices: []string{"on", "off"}},
		{name: "start", description: "Start the connector"},
		{name: "stop", description: "Stop the connector"},
		{name: "disconnect", description: "Stop the connector"},
		{name: "status", description: "Show connector status"},
	},
}

// ConnectorCommandMenu exposes only finite connector actions. Actions that
// need credentials stay as input prefixes and never include configured values.
func ConnectorCommandMenu(platform string, args []string, profiles []string) (protocol.CommandMenu, bool) {
	platform = strings.ToLower(platform)
	actions, ok := connectorMenuActions[platform]
	if !ok || len(args) > 1 {
		return protocol.CommandMenu{}, false
	}
	prefix := "/im connect " + platform
	if len(args) == 0 {
		items := make([]protocol.CommandMenuItem, 0, len(actions))
		for _, action := range actions {
			items = append(items, protocol.CommandMenuItem{
				Value: prefix + " " + action.name, Label: action.name,
				Description: action.description,
				Submit:      !action.input && !action.profiles && len(action.choices) == 0,
			})
		}
		return protocol.CommandMenu{Title: connectorMenuTitles[platform] + " actions", Items: items}, true
	}
	name := strings.ToLower(args[0])
	for _, action := range actions {
		if action.name != name {
			continue
		}
		values := action.choices
		if action.profiles {
			values = append([]string(nil), profiles...)
			sort.Strings(values)
		}
		if len(values) == 0 && !action.profiles {
			return protocol.CommandMenu{}, false
		}
		items := make([]protocol.CommandMenuItem, 0, len(values))
		for _, value := range values {
			items = append(items, protocol.CommandMenuItem{
				Value: prefix + " " + name + " " + value,
				Label: value, Submit: true,
			})
		}
		return protocol.CommandMenu{
			Title: prefix + " " + name, Empty: "No profiles configured", Items: items,
		}, true
	}
	return protocol.CommandMenu{}, false
}

// FormatMenu is the universal text fallback for transports without buttons.
func FormatMenu(prompt *MenuPrompt) string {
	if prompt == nil {
		return ""
	}
	title := strings.TrimSpace(prompt.Title)
	if title == "" {
		title = "Commands"
	}
	if len(prompt.Choices) == 0 {
		empty := strings.TrimSpace(prompt.Empty)
		if empty == "" {
			empty = "No choices available"
		}
		return title + "\n\n" + empty
	}
	var b strings.Builder
	b.WriteString(title)
	number := 0
	for _, row := range prompt.Rows() {
		b.WriteString("\n\n")
		for i, choice := range row {
			if i > 0 {
				b.WriteString("    ")
			}
			number++
			fmt.Fprintf(&b, "%d. %s", number, choice.Label)
		}
		if row[0].Description != "" {
			b.WriteString(" — ")
			b.WriteString(row[0].Description)
		}
	}
	b.WriteString("\n\n回复序号进行选择。")
	return b.String()
}
