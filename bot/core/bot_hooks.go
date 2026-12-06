package core

import (
	"context"
	"fmt"
	"strings"

	"nekocode/bot/command"
	"nekocode/bot/policy"
	"nekocode/bot/policy/contract"
	"nekocode/protocol"
	"nekocode/util/i18n"
)

// Capture the policy belonging to this command registration. A runtime rebuild
// installs a new registration alongside the new agent.
func registerHooksCommand(p *command.Parser, gov *policy.Policy) {
	menuFor := func(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		lang := i18n.FromContext(ctx, i18n.Chinese)
		snapshot := gov.Inspect()
		if len(cmd.Args) == 0 {
			return hooksMenu(snapshot, lang), true
		}
		if len(cmd.Args) == 1 {
			if strings.EqualFold(cmd.Args[0], "active") {
				return hookDetails(snapshot, nil, lang), true
			}
			for _, spec := range contract.Points() {
				if strings.EqualFold(cmd.Args[0], spec.Name) {
					return hookDetails(snapshot, &spec, lang), true
				}
			}
		}
		return protocol.CommandMenu{BrowseRoot: "/hooks", Title: "Hooks", Empty: lang.Text("用法 /hooks、/hooks active 或 /hooks <事件名>。", "Usage: /hooks, /hooks active or /hooks <event>.")}, true
	}
	p.RegisterLocalInfo("hooks", "查看生命周期事件与当前激活的 Hook", func(ctx context.Context, cmd *command.Command) (string, bool) {
		menu, _ := menuFor(ctx, cmd)
		var out strings.Builder
		out.WriteString(menu.Title)
		for _, row := range menu.Items {
			fmt.Fprintf(&out, "\n%-18s  %s", row.Label, row.Description)
		}
		if len(menu.Items) == 0 {
			out.WriteString("\n" + menu.Empty)
		}
		return out.String(), true
	})
	p.RegisterMenu("hooks", menuFor)
}

func hooksMenu(snapshot policy.Inspection, lang i18n.Language) protocol.CommandMenu {
	type counts struct{ registered, active int }
	byPoint := make(map[policy.HookPoint]counts)
	active := 0
	for _, h := range snapshot.Hooks {
		n := byPoint[h.Point]
		n.registered++
		if !h.OnceCompleted {
			n.active++
			active++
		}
		byPoint[h.Point] = n
	}
	points := contract.Points()
	menu := protocol.CommandMenu{BrowseRoot: "/hooks", Title: fmt.Sprintf(lang.Text("Hooks · %d 个事件 · 已注册 %d · 激活 %d", "Hooks · %d events · %d registered · %d active"), len(points), len(snapshot.Hooks), active)}
	menu.Items = append(menu.Items, protocol.CommandMenuItem{Value: "/hooks active", Label: lang.Text("当前激活", "Active hooks"), Description: lang.Text("查看名称与执行状态", "View hook names and execution status")})
	for _, spec := range points {
		n := byPoint[spec.Point]
		menu.Items = append(menu.Items, protocol.CommandMenuItem{
			Label: spec.Name, Value: "/hooks " + spec.Name,
			Description: fmt.Sprintf(lang.Text("已注册 %d  激活 %d  %s", "%d registered  %d active  %s"), n.registered, n.active, lang.Text(spec.Description, spec.EnglishDescription)),
		})
	}
	return menu
}

func hookDetails(snapshot policy.Inspection, spec *contract.PointSpec, lang i18n.Language) protocol.CommandMenu {
	menu := protocol.CommandMenu{BrowseRoot: "/hooks", Title: lang.Text("当前激活的 Hooks", "Active hooks"), Empty: lang.Text("当前没有激活的 Hook。", "No active hooks.")}
	if spec != nil {
		menu.Title = spec.Name + " · " + lang.Text(spec.Description, spec.EnglishDescription)
		menu.Empty = lang.Text("此事件尚未注册 Hook。", "No hooks registered for this event.")
	}
	for _, h := range snapshot.Hooks {
		if (spec == nil && h.OnceCompleted) || (spec != nil && h.Point != spec.Point) {
			continue
		}
		mode, status := "observer", lang.Text("已激活", "Active")
		if h.Guard {
			mode = "guard"
		}
		switch {
		case snapshot.Active != nil && snapshot.Active.Hook == h.Name && snapshot.Active.Point == h.Point:
			status = lang.Text("执行中", "Running")
		case h.OnceCompleted:
			status = lang.Text("本作用域已执行", "Already ran in this scope")
		}
		description := mode + " · " + status
		if spec == nil {
			point, _ := h.Point.Spec()
			description = point.Name + " · " + description
		}
		menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: h.Name, Description: description})
	}
	return menu
}
