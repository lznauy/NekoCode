package core

import (
	"context"
	"fmt"
	"strings"

	"nekocode/bot/command"
	"nekocode/bot/policy"
	"nekocode/bot/policy/contract"
	"nekocode/protocol"
)

// Capture the policy belonging to this command registration. A runtime rebuild
// installs a new registration alongside the new agent.
func registerHooksCommand(p *command.Parser, gov *policy.Policy) {
	menuFor := func(_ context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		snapshot := gov.Inspect()
		if len(cmd.Args) == 0 {
			return hooksMenu(snapshot), true
		}
		if len(cmd.Args) == 1 {
			if strings.EqualFold(cmd.Args[0], "active") {
				return hookDetails(snapshot, nil), true
			}
			for _, spec := range contract.Points() {
				if strings.EqualFold(cmd.Args[0], spec.Name) {
					return hookDetails(snapshot, &spec), true
				}
			}
		}
		return protocol.CommandMenu{BrowseRoot: "/hooks", Title: "Hooks", Empty: "用法 /hooks、/hooks active 或 /hooks <事件名>。"}, true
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

func hooksMenu(snapshot policy.Inspection) protocol.CommandMenu {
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
	menu := protocol.CommandMenu{BrowseRoot: "/hooks", Title: fmt.Sprintf("Hooks · %d 个事件 · 已注册 %d · 激活 %d", len(points), len(snapshot.Hooks), active)}
	menu.Items = append(menu.Items, protocol.CommandMenuItem{Value: "/hooks active", Label: "当前激活", Description: "查看名称与执行状态"})
	for _, spec := range points {
		n := byPoint[spec.Point]
		menu.Items = append(menu.Items, protocol.CommandMenuItem{
			Label: spec.Name, Value: "/hooks " + spec.Name,
			Description: fmt.Sprintf("已注册 %d  激活 %d  %s", n.registered, n.active, spec.Description),
		})
	}
	return menu
}

func hookDetails(snapshot policy.Inspection, spec *contract.PointSpec) protocol.CommandMenu {
	menu := protocol.CommandMenu{BrowseRoot: "/hooks", Title: "当前激活的 Hooks", Empty: "当前没有激活的 Hook。"}
	if spec != nil {
		menu.Title = spec.Name + " · " + spec.Description
		menu.Empty = "此事件尚未注册 Hook。"
	}
	for _, h := range snapshot.Hooks {
		if (spec == nil && h.OnceCompleted) || (spec != nil && h.Point != spec.Point) {
			continue
		}
		mode, status := "observer", "已激活"
		if h.Guard {
			mode = "guard"
		}
		switch {
		case snapshot.Active != nil && snapshot.Active.Hook == h.Name && snapshot.Active.Point == h.Point:
			status = "执行中"
		case h.OnceCompleted:
			status = "本作用域已执行"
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
