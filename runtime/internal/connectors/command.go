package connectors

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/protocol"
)

// Command recognizes the same /im actions for admission, execution and menus.
// Leave argument text untouched until the caller needs to dispatch an action.
func (m *Manager) Command(input string) (string, bool) {
	name, tail := slash.Split(input)
	switch name {
	case "/im":
	case "/connect", "/disconnect":
		tail = strings.TrimSpace(input)[1:]
	default:
		return "", false
	}
	return tail, m.Available()
}

func (m *Manager) Execute(ctx context.Context, tail string) (string, error) {
	args := strings.Fields(tail)
	lang := i18n.FromContext(ctx, i18n.English)
	if len(args) == 0 {
		return m.Devices(), nil
	}
	switch strings.ToLower(args[0]) {
	case "connect":
		return m.Handle(ctx, args[1:])
	case "disconnect":
		if len(args) > 2 {
			break
		}
		if len(args) == 1 {
			return m.Disconnect("")
		}
		_, err := m.Disconnect(args[1])
		return "", err
	}
	return "", errors.New(lang.Text("用法：/im connect <渠道> 或 /im disconnect <渠道>", "Usage: /im connect <channel> or /im disconnect <channel>"))
}

func (m *Manager) commandMenu(ctx context.Context, name string, args []string) (protocol.CommandMenu, bool) {
	conn, err := m.connector(ctx, strings.ToLower(strings.TrimSpace(name)))
	if err != nil {
		return protocol.CommandMenu{}, false
	}
	provider, ok := conn.(ConnectorCommandMenu)
	if !ok {
		return protocol.CommandMenu{}, false
	}
	return provider.CommandMenu(ctx, args)
}

func (m *Manager) Menu(ctx context.Context, tail string) (protocol.CommandMenu, bool) {
	args := strings.Fields(tail)
	if len(args) == 0 {
		return protocol.CommandMenu{Title: "Messaging channels", Items: []protocol.CommandMenuItem{
			{Value: "/im connect", Label: "Connect or configure"},
			{Value: "/im disconnect", Label: "Disconnect"},
		}}, true
	}
	command := "/im " + strings.ToLower(args[0])
	args = args[1:]
	connect := command == "/im connect"
	disconnect := command == "/im disconnect"
	if connect && len(args) >= 1 && len(args) <= 2 {
		menu, ok := m.commandMenu(ctx, args[0], args[1:])
		if ok {
			// Keep menu entries under /im even when a provider uses the /connect shortcut.
			qualify := func(value string) string {
				if tail, ok := strings.CutPrefix(value, "/connect "); ok {
					return command + " " + tail
				}
				return value
			}
			menu.Title = qualify(menu.Title)
			menu.Items = slices.Clone(menu.Items)
			for i := range menu.Items {
				menu.Items[i].Value = qualify(menu.Items[i].Value)
			}
		}
		return menu, ok
	}
	if len(args) != 0 || !connect && !disconnect {
		return protocol.CommandMenu{}, false
	}
	view := m.View()
	items := make([]protocol.CommandMenuItem, 0, len(view.Connectors))
	for _, connector := range view.Connectors {
		if disconnect && !connector.Initialized {
			continue
		}
		description := connector.Status
		if description == "" {
			description = "registered"
		}
		items = append(items, protocol.CommandMenuItem{
			Value: command + " " + connector.Name, Label: connector.Name,
			Description: description, Submit: disconnect,
		})
	}
	if connect {
		return protocol.CommandMenu{Title: "Choose connector", Empty: "No connectors registered", Items: items}, true
	}
	return protocol.CommandMenu{Title: "Disconnect connector", Empty: "No active connectors", Items: items}, true
}
