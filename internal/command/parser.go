package command

import (
	"context"
	"sort"
	"strings"
	"sync"

	"nekocode/internal/slash"
	"nekocode/protocol"
)

const (
	SlashPrefix  = "/"
	DollarPrefix = "$"
)

// Command binds the selected handler and its run policy together. A refresh
// cannot replace the implementation between admission and execution.
type Command struct {
	prefix string
	name   string
	args   string // Trimmed once, with internal whitespace preserved.
	access slash.Access
	run    actionFunc
}

func (cmd Command) Registered() bool { return cmd.run != nil }

// Local commands do not start a foreground run.
func (cmd Command) Local() bool { return cmd.access == slash.Local }

// Changing MCP connections must serialize with runs, even from a local menu.
// Status and OAuth actions remain available during a task.
func (cmd Command) RequiresExclusiveAccess() bool {
	return !cmd.Local() || cmd.name == "mcp" && slash.ParseMCP(cmd.args).Toggle()
}

// Skill activation and compaction read the current role's conversation.
func (cmd Command) NeedsRoleHistory() bool {
	return cmd.Registered() && (cmd.prefix == DollarPrefix || cmd.name == "compact")
}

func (cmd Command) NeedsWriter() bool {
	return cmd.Registered() && (cmd.access == slash.WriterOnly || cmd.access == slash.SaveHistory)
}

func (cmd Command) SavesHistory() bool { return cmd.Registered() && cmd.access == slash.SaveHistory }

// Handlers and menu providers receive only the original argument text.
type textFunc = func(context.Context, string) string
type actionFunc func(context.Context, string) (protocol.CommandResult, error)

// Handled finishes a command with user-visible feedback.
func Handled(text string) (protocol.CommandResult, error) {
	return protocol.CommandResult{Action: protocol.CommandHandled, Output: text}, nil
}

func textAction(f textFunc) actionFunc {
	return func(ctx context.Context, args string) (protocol.CommandResult, error) {
		return Handled(f(ctx, args))
	}
}

type menuFunc = func(ctx context.Context, args string) (protocol.CommandMenu, bool)

type commandKey struct {
	Prefix string
	Name   string
}

type commandEntry struct {
	DisplayName string
	Description string
	Handler     actionFunc
	Menu        menuFunc
	Local       bool
	// Hidden keeps the command out of listings and completions while it
	// stays executable — for internal commands that a richer UI invokes
	// on the user's behalf (e.g. the /mcp menu driving OAuth actions).
	Hidden bool
}

type Parser struct {
	mu       sync.RWMutex
	handlers map[commandKey]commandEntry
}

func NewParser() *Parser {
	return &Parser{handlers: make(map[commandKey]commandEntry)}
}

// RegisterInfo registers an ordinary slash command that replies with text.
func (p *Parser) RegisterInfo(name, description string, f textFunc) {
	p.register(name, description, commandEntry{Handler: textAction(f)})
}

// RegisterLocalInfo registers a command that runs without a model turn.
func (p *Parser) RegisterLocalInfo(name, description string, f textFunc) {
	p.register(name, description, commandEntry{Handler: textAction(f), Local: true})
}

// RegisterHiddenInfo omits local actions such as OAuth from command pickers.
func (p *Parser) RegisterHiddenInfo(name, description string, f textFunc) {
	p.register(name, description, commandEntry{Handler: textAction(f), Local: true, Hidden: true})
}

// RegisterAction is for commands that can start a model turn or return an error.
func (p *Parser) RegisterAction(name, description string, f actionFunc) {
	p.register(name, description, commandEntry{Handler: f})
}

func (p *Parser) register(name, description string, entry commandEntry) {
	entry.DisplayName = strings.TrimSpace(name)
	if entry.DisplayName == "" {
		return
	}
	entry.Description = strings.TrimSpace(description)
	key := commandKey{Prefix: SlashPrefix, Name: strings.ToLower(entry.DisplayName)}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry.Menu = p.handlers[key].Menu
	p.handlers[key] = entry
}

// RegisterMenu adds a dynamic picker to an existing slash command. Commands
// without a finite set of choices keep their normal text behavior.
func (p *Parser) RegisterMenu(name string, menu menuFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		return
	}
	key := commandKey{Prefix: SlashPrefix, Name: strings.ToLower(displayName)}
	entry, exists := p.handlers[key]
	if !exists {
		return
	}
	entry.Menu = menu
	p.handlers[key] = entry
}

// Publish all dollar commands under a single lock. A parsed command keeps
// the original spelling for the case-sensitive skill registry.
func (p *Parser) replaceSkills(names []string, load func(name, args string) (protocol.CommandResult, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range p.handlers {
		if key.Prefix == DollarPrefix {
			delete(p.handlers, key)
		}
	}
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			key := commandKey{Prefix: DollarPrefix, Name: strings.ToLower(name)}
			p.handlers[key] = commandEntry{
				DisplayName: name, Description: "Load this skill",
				Handler: func(_ context.Context, args string) (protocol.CommandResult, error) {
					return load(name, args)
				},
			}
		}
	}
}

// Callbacks execute after lookup releases the lock, allowing reentrant menus
// and commands such as /help to read the registry without deadlocking.
func (p *Parser) lookup(key commandKey) (commandEntry, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	entry, ok := p.handlers[key]
	return entry, ok
}

func (p *Parser) Commands() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	names := make([]string, 0, len(p.handlers))
	for key, entry := range p.handlers {
		if entry.Hidden {
			continue
		}
		names = append(names, key.Prefix+entry.DisplayName)
	}
	sort.Strings(names)
	return names
}

// RootMenu returns the registered commands under one prefix. Root choices
// never auto-submit: selecting one either expands its menu or fills the input
// for an explicit second confirmation.
func (p *Parser) RootMenu(prefix string) protocol.CommandMenu {
	p.mu.RLock()
	defer p.mu.RUnlock()
	prefix = normalizePrefix(prefix)
	items := make([]protocol.CommandMenuItem, 0, len(p.handlers))
	for key, entry := range p.handlers {
		if key.Prefix != prefix || entry.Hidden {
			continue
		}
		items = append(items, protocol.CommandMenuItem{
			Value:       prefix + entry.DisplayName,
			Label:       prefix + entry.DisplayName,
			Description: entry.Description,
			Submit:      false,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Value < items[j].Value })
	title := "Commands"
	if prefix == DollarPrefix {
		title = "Skills"
	}
	return protocol.CommandMenu{Title: title, Empty: "No commands available", Items: items}
}

// IsSlashCommand checks only the command name. A long /plan or /goal
// payload does not need an argument slice for discovery.
func (p *Parser) IsSlashCommand(input string) bool {
	head, _ := slash.Split(input)
	if head == "" {
		return false
	}
	_, ok := p.lookup(commandKey{Prefix: SlashPrefix, Name: head[1:]})
	return ok
}

// resolve snapshots the handler and policy without splitting the payload.
// Unknown slash names remain text. Unknown skills produce a diagnostic.
func (p *Parser) resolve(input string) (Command, menuFunc) {
	head, args := slash.Split(input)
	if head == "" {
		if !strings.HasPrefix(strings.TrimSpace(input), DollarPrefix) {
			return Command{}, nil
		}
		head, args = slash.CutWord(input)
		head = strings.ToLower(head)
	}
	key := commandKey{Prefix: head[:1], Name: head[1:]}
	entry, registered := p.lookup(key)
	if !registered && key.Prefix == SlashPrefix {
		return Command{}, nil
	}
	cmd := Command{prefix: key.Prefix, name: key.Name, args: args, run: entry.Handler}
	switch {
	case registered && key.Prefix == DollarPrefix:
		cmd.name = entry.DisplayName
	case entry.Local:
		cmd.access = slash.Local
	case key.Prefix == SlashPrefix:
		cmd.access = slash.PolicyFor(head, args).Access
	}
	return cmd, entry.Menu
}

// SubmissionNeedsWriter includes ordinary conversation as well as commands.
func (p *Parser) SubmissionNeedsWriter(input string) bool {
	cmd, _ := p.resolve(input)
	return cmd.name == "" || cmd.NeedsWriter()
}

func (p *Parser) Parse(input string) Command {
	cmd, _ := p.resolve(input)
	return cmd
}

func (cmd Command) Execute(ctx context.Context) (protocol.CommandResult, error) {
	if !cmd.Registered() {
		if cmd.prefix == DollarPrefix && cmd.name != "" {
			return Handled("Unknown command: " + cmd.prefix + cmd.name + ". Type /help for available commands.")
		}
		return protocol.CommandResult{Action: protocol.CommandIgnored}, nil
	}
	if err := ctx.Err(); err != nil {
		return Handled("Command cancelled: " + err.Error())
	}
	return cmd.run(ctx, cmd.args)
}

// Menu resolves the next finite set of choices for the current command input.
func (p *Parser) Menu(ctx context.Context, input string) (protocol.CommandMenu, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == SlashPrefix || trimmed == DollarPrefix {
		return p.RootMenu(trimmed), true
	}
	cmd, menu := p.resolve(input)
	if menu == nil || ctx.Err() != nil {
		return protocol.CommandMenu{}, false
	}
	return menu(ctx, cmd.args)
}

func normalizePrefix(prefix string) string {
	if prefix == DollarPrefix {
		return DollarPrefix
	}
	return SlashPrefix
}
