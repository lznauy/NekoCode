package commands

import (
	"context"
	"slices"
	"sort"
	"strings"

	"nekocode/protocol"
	connector "nekocode/runtime/internal/connectors"
)

func (r *Registry) Menu(ctx context.Context, input string, service func(context.Context, string) (protocol.CommandMenu, bool), connectors *connector.Manager) (protocol.CommandMenu, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "/" {
		var menu protocol.CommandMenu
		if service != nil {
			menu, _ = service(ctx, "/")
		}
		runtimeMenu, _ := r.menu(ctx, "/", connectors)
		return mergeCommandMenus(menu, runtimeMenu), true
	}
	if service != nil {
		if menu, ok := service(ctx, trimmed); ok {
			return menu, true
		}
	}
	return r.menu(ctx, trimmed, connectors)
}

func (r *Registry) menu(ctx context.Context, input string, connectors *connector.Manager) (protocol.CommandMenu, bool) {
	parts := commandFields(input)
	if len(parts) == 0 {
		return protocol.CommandMenu{}, false
	}
	command := strings.ToLower(parts[0])
	if command == "/im" && r.Contains("/im") {
		if len(parts) == 1 {
			return protocol.CommandMenu{Title: "Messaging channels", Items: []protocol.CommandMenuItem{
				{Value: "/im connect", Label: "Connect or configure"},
				{Value: "/im disconnect", Label: "Disconnect"},
			}}, true
		}
		command = "/im " + strings.ToLower(parts[1])
		parts = parts[1:]
	}
	connect := command == "/im connect"
	disconnect := command == "/im disconnect"
	if connect && len(parts) >= 2 && len(parts) <= 3 {
		menu, ok := connectors.CommandMenu(ctx, parts[1], parts[2:])
		if ok {
			// Adapt older connector plug-ins that still return /connect paths.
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
	if len(parts) != 1 {
		return protocol.CommandMenu{}, false
	}
	if command == "/" {
		r.mu.RLock()
		items := make([]protocol.CommandMenuItem, 0, len(r.entries))
		for name, entry := range r.entries {
			items = append(items, protocol.CommandMenuItem{
				Value: "/" + name, Label: "/" + name, Description: entry.description,
			})
		}
		r.mu.RUnlock()
		sort.Slice(items, func(i, j int) bool { return items[i].Value < items[j].Value })
		return protocol.CommandMenu{Title: "Commands", Empty: "No commands available", Items: items}, true
	}
	if !connect && !disconnect {
		return protocol.CommandMenu{}, false
	}
	view := connectors.View()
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

func mergeCommandMenus(menus ...protocol.CommandMenu) protocol.CommandMenu {
	merged := protocol.CommandMenu{Title: "Commands", Empty: "No commands available"}
	seen := make(map[string]bool)
	for _, menu := range menus {
		for _, item := range menu.Items {
			if item.Value == "" || seen[item.Value] {
				continue
			}
			seen[item.Value] = true
			merged.Items = append(merged.Items, item)
		}
	}
	sort.Slice(merged.Items, func(i, j int) bool { return merged.Items[i].Value < merged.Items[j].Value })
	return merged
}
