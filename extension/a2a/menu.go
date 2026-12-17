package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"nekocode/internal/cleanup"
	"nekocode/internal/i18n"
	"nekocode/internal/secrets"
	"nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/tools/core"
)

const menuRevisionFlag = "--if-match="

// Menu reads only local state. Remote operations run when a leaf is submitted.
func (m *Manager) Menu(ctx context.Context, args []string) (protocol.CommandMenu, bool) {
	lang := i18n.FromContext(ctx, i18n.Chinese)
	if len(args) == 1 && args[0] == "tasks" {
		menu := protocol.CommandMenu{Title: lang.Text("本会话最近的 A2A 任务", "Recent A2A tasks in this session"), Empty: lang.Text("当前会话还没有已保存的 A2A 任务。", "No A2A tasks saved in this session."), Items: []protocol.CommandMenuItem{}}
		tasks, skipped, err := m.recentTasks(ctx)
		if err != nil {
			menu.Empty = displayOutput(err.Error())
			return menu, true
		}
		if skipped != 0 {
			menu.Title += fmt.Sprintf(lang.Text(" · 已跳过 %d 条不可读记录", " · skipped %d unreadable records"), skipped)
			menu.Empty = lang.Text("没有可读取的任务记录。", "No readable task records.")
		}
		for _, task := range tasks {
			menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: task.Agent + " · " + task.Created, Description: task.Ref, Value: "/a2a status " + task.Ref, Submit: true})
		}
		return menu, true
	}
	if len(args) > 1 || (len(args) == 1 && args[0] != "check") {
		return protocol.CommandMenu{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	menu := protocol.CommandMenu{Title: lang.Text("检查 A2A Agent", "Check A2A agents"), Empty: lang.Text("没有已启用的 Agent，请查看 /a2a setup。", "No enabled agents. See /a2a setup."), Items: []protocol.CommandMenuItem{}}
	agents := m.agents
	if m.loadErr != nil {
		menu.Empty = lang.Text("配置读取失败，请修正文件后运行 /a2a reload。\n", "Could not read the configuration. Fix the file and run /a2a reload.\n") + displayOutput(m.loadErr.Error())
		agents = nil
	}
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		cfg := agents[name]
		description := cfg.displayDescription()
		target := name + " " + menuRevisionFlag + m.menuRevision(name, cfg)
		check := protocol.CommandMenuAction{Label: "检查", Value: "/a2a check " + target}
		if len(args) != 0 {
			if cfg.enabled() {
				menu.Items = append(menu.Items, protocol.CommandMenuItem{Key: name, Label: name, Description: description, Value: check.Value, Submit: true})
			}
			continue
		}
		row := protocol.CommandMenuItem{Key: name, Label: name, Description: description, Tag: cfg.statusLabel(), Submit: true}
		if cfg.enabled() {
			row.Actions = []protocol.CommandMenuAction{{Label: "停用", Value: "/a2a disable " + target, RefreshMenu: "/a2a"}, check}
		} else {
			row.Actions = []protocol.CommandMenuAction{{Label: "启用", Value: "/a2a enable " + target, RefreshMenu: "/a2a"}}
		}
		row.Value = row.Actions[0].Value
		menu.Items = append(menu.Items, row)
	}
	if len(args) == 0 {
		menu.Title = lang.Text("外部 Agent · A2A", "External agents · A2A")
		reload := protocol.CommandMenuItem{Label: "重新加载配置", Value: "/a2a reload", Submit: true}
		if m.loadErr != nil {
			menu.Title += lang.Text(" · 配置读取失败", " · configuration error")
			reload.Description = menu.Empty
		}
		menu.Items = append(menu.Items,
			protocol.CommandMenuItem{Label: "配置示例", Description: m.path(), Value: "/a2a setup", Submit: true},
			protocol.CommandMenuItem{Label: "本会话任务", Description: "选择已派发的任务，查询远端进度", Value: "/a2a tasks"}, reload)
	}
	return menu, true
}

type savedTask struct {
	Agent   string `json:"agent"`
	Ref     string `json:"ref"`
	Created string `json:"saved_at"`
}

const recentTaskLimit = 20

func (m *Manager) recentTasks(ctx context.Context) ([]savedTask, int, error) {
	root, err := m.taskRoot(false)
	if errors.Is(err, errNoSession) || errors.Is(err, os.ErrNotExist) {
		return []savedTask{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer cleanup.Close(root)
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, 0, err
	}
	type file struct {
		name  string
		saved time.Time
	}
	var files []file
	skipped := 0
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		ref := strings.TrimSuffix(e.Name(), ".json")
		if id, err := uuid.Parse(ref); err != nil || id.String() != ref {
			continue
		}
		info, err := root.Lstat(e.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			skipped++
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, file{e.Name(), info.ModTime()})
	}
	slices.SortStableFunc(files, func(a, b file) int { return b.saved.Compare(a.saved) })
	tasks := make([]savedTask, 0, min(len(files), recentTaskLimit))
	for _, f := range files {
		if len(tasks) == recentTaskLimit {
			break
		}
		record, err := readBinding(ctx, root, f.name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			skipped++
			continue
		}
		tasks = append(tasks, savedTask{Agent: record.Agent, Ref: strings.TrimSuffix(f.name, ".json"), Created: f.saved.Format(time.RFC3339)})
	}
	return tasks, skipped, nil
}

func formatTaskStatus(out result) string {
	task := out.Task
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %s", task.Status.State, out.Ref)
	if out.Saved {
		b.WriteString(" · 本地已保存的终态")
	}
	if out.Warning != "" {
		fmt.Fprintf(&b, "\n%s", out.Warning)
	}
	writeParts := func(parts a2a.ContentParts) {
		for _, p := range parts {
			if p == nil {
				continue
			}
			if value := p.Text(); value != "" {
				fmt.Fprintf(&b, "\n%s", value)
			} else if u := p.URL(); u != "" {
				fmt.Fprintf(&b, "\n文件 %s %s %s", p.Filename, p.MediaType, u)
			} else if raw, ok := p.Content.(a2a.Raw); ok {
				fmt.Fprintf(&b, "\n文件 %s %s (%d B)", p.Filename, p.MediaType, len(raw))
			} else if data, ok := p.Content.(a2a.Data); ok {
				if encoded, err := json.Marshal(data.Value); err == nil {
					fmt.Fprintf(&b, "\n%s", encoded)
				}
			}
		}
	}
	if task.Status.Message != nil {
		writeParts(task.Status.Message.Parts)
	}
	if last := lastAgentMessage(task); last != nil {
		b.WriteString("\n最近一条 Agent 消息")
		writeParts(last.Parts)
	}
	for _, artifact := range task.Artifacts {
		if artifact != nil {
			writeParts(artifact.Parts)
		}
	}
	return displayOutput(b.String())
}

func displayOutput(value string) string {
	return core.LimitOutput(secrets.Redact(text.NormalizeTerminalOutput(value)), 8192)
}

func (m *Manager) Command(ctx context.Context, args []string) string {
	var revision string
	if len(args) == 3 && (args[0] == "enable" || args[0] == "disable" || args[0] == "check") {
		if value, ok := strings.CutPrefix(args[2], menuRevisionFlag); ok && value != "" {
			revision = value
			args = args[:2]
		}
	}
	if len(args) == 2 && (args[0] == "enable" || args[0] == "disable") {
		if err := m.setEnabled(ctx, args[1], args[0] == "enable", revision); err != nil {
			return displayOutput(err.Error())
		}
		// Interactive clients reflect this change in their status/menu UI, so
		// avoid adding a redundant chat message. Text clients still get a clear
		// confirmation they can read in their transcript.
		if protocol.HasCommandStatusDisplay(ctx) {
			return ""
		}
		if args[0] == "enable" {
			return args[1] + " 已启用。"
		}
		return args[1] + " 已停用。"
	}
	if len(args) == 1 && args[0] == "setup" {
		return fmt.Sprintf("配置文件：%s\n\n%s\n\n将 reviewer 和服务地址换成实际值。enabled 默认为 true，设为 false 可停用。\n\n服务要求 Authorization: Bearer 时，用 bearer_token 填实际密钥，只填密钥本身。服务要求 X-API-Key 时，用 api_key 填实际密钥。这两种写法都无需 export。\n如果密钥已存在环境变量中，改用 bearer_token_env 或 api_key_env，只填变量名，例如 RESEARCH_A2A_TOKEN。每组凭证只选一个字段。\n\n保存后运行 /a2a reload，再用 /a2a check <别名> 检查连接。", m.path(), `{
  "agents": {
    "reviewer": { "base_url": "https://review.example.com", "enabled": true }
  }
}`)
	}
	if len(args) == 1 && args[0] == "tasks" {
		tasks, skipped, err := m.recentTasks(ctx)
		if err != nil {
			return displayOutput(err.Error())
		}
		if len(tasks) == 0 && skipped == 0 {
			return "当前会话还没有已保存的 A2A 任务。"
		}
		var out strings.Builder
		fmt.Fprintf(&out, "当前会话的最近 %d 个 A2A 任务（/a2a status <ref> 查询进度）", len(tasks))
		for _, task := range tasks {
			fmt.Fprintf(&out, "\n%s  %s  %s", task.Agent, task.Created, task.Ref)
		}
		if skipped != 0 {
			fmt.Fprintf(&out, "\n已跳过 %d 条不可读记录。", skipped)
		}
		return out.String()
	}
	if len(args) == 2 && args[0] == "status" {
		out, err := m.task(ctx, "status", args[1])
		if err != nil {
			return displayOutput(err.Error())
		}
		return formatTaskStatus(out)
	}
	if len(args) == 1 && args[0] == "reload" {
		err := m.Reload(ctx)
		if err == nil && protocol.HasCommandStatusDisplay(ctx) {
			return ""
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err.Error()
		}
		return m.inventory(true)
	}
	if len(args) == 0 {
		return m.inventory(true)
	}
	if len(args) == 2 && args[0] == "check" {
		cfg, err := m.enabledSelection(args[1], revision)
		if err != nil {
			return displayOutput(err.Error())
		}
		remote, err := m.connectConfigured(ctx, args[1], cfg, nil)
		if err != nil {
			return displayOutput(err.Error())
		}
		defer func() { _ = remote.client.Destroy() }()
		return displayOutput(fmt.Sprintf("%s 的 Agent Card 可用 · %s · A2A %s %s\n任务端点：%s\n任务接口鉴权会在派单时验证。", args[1], remote.name, remote.endpoint.ProtocolVersion, remote.endpoint.ProtocolBinding, remote.endpoint.URL))
	}
	return "Usage: /a2a [setup | reload | enable <agent> | disable <agent> | check <agent> | tasks | status <ref>]"
}
