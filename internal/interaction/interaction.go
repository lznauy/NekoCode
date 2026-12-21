// Package interaction contains rendering-neutral behavior shared by
// interaction surfaces.
package interaction

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"nekocode/internal/i18n"
	"nekocode/internal/text"
	"nekocode/protocol"
)

// WorkspaceApprovalLabel describes the extent of the workspace access being granted.
func WorkspaceApprovalLabel(target string) string {
	switch target {
	case "file":
		return "仅此文件"
	case "directory":
		return "目录及其子项"
	default:
		return "工作区"
	}
}

// ToolBrief returns a short human-readable summary of a tool call's
// arguments, suitable for rendering next to the tool name.
func ToolBrief(toolName, rawArgs string) string {
	if strings.HasPrefix(toolName, "子任务") || strings.HasPrefix(toolName, "Subtask ") {
		return text.TruncateByRune(strings.TrimSpace(rawArgs), 60)
	}
	if toolName == "todo_create" || toolName == "todo_update" || toolName == "todo_write" {
		var args struct {
			Todos   []json.RawMessage `json:"todos"`
			Titles  []string
			Updates []json.RawMessage
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err == nil {
			if n := len(args.Todos) + len(args.Titles) + len(args.Updates); n > 0 {
				return fmt.Sprintf("%d items", n)
			}
		}
		return ""
	}
	args := parseToolArgs(rawArgs)
	switch toolName {
	case "read":
		p := args["path"]
		if s, ok := args["startLine"]; ok {
			if e, ok2 := args["endLine"]; ok2 {
				return fmt.Sprintf("%s %s-%s", p, s, e)
			}
		}
		return p
	case "write", "list", "tree", "edit":
		return args["path"]
	case "shell":
		return args["command"]
	case "process":
		return processBrief(args)
	case "glob":
		return args["pattern"]
	case "grep":
		if p := args["path"]; p != "" {
			return strings.TrimSpace(args["pattern"] + " " + p)
		}
		return args["pattern"]
	case "web_search", "web_fetch", "web_extract":
		q := args["query"]
		if q == "" {
			q = args["url"]
		}
		return text.TruncateByRune(q, 60)
	case "task", "task_batch":
		detail := args["title"]
		if detail == "" {
			detail = args["description"]
		}
		if detail == "" {
			line, _, _ := strings.Cut(args["prompt"], "\n")
			detail = text.TruncateByRune(strings.Trim(line, " \""), 30)
		}
		if detail == "" && toolName == "task_batch" {
			if n := batchItemCount(rawArgs); n > 0 {
				detail = fmt.Sprintf("%d items", n)
			}
		}
		return taskBrief(args, detail)
	default:
		// Use the first nonempty public argument in key order for a stable brief.
		var key, value string
		for k, v := range args {
			if k != "_preview" && k != "_sub_callback" && strings.TrimSpace(v) != "" && (value == "" || k < key) {
				key, value = k, v
			}
		}
		return text.TruncateByRune(value, 50)
	}
}

func taskBrief(args map[string]string, detail string) string {
	profile := args["profile"]
	if profile == "" {
		profile = "coder"
	}
	if skills := args["skills"]; skills != "" && skills != "[]" {
		profile += " + " + skills
	}
	if strings.TrimSpace(detail) == "" {
		return profile
	}
	return profile + " · " + detail
}

func batchItemCount(rawArgs string) int {
	var parsed struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal([]byte(rawArgs), &parsed) != nil {
		return 0
	}
	return len(parsed.Items)
}

// ActivityPreview produces a single-line, detached preview without building
// a word list or copying the unbounded remainder of a prompt or command.
func ActivityPreview(content string) string {
	const limit = 160
	var out strings.Builder
	out.Grow(min(len(content), limit))
	left := limit
	for word := range strings.FieldsSeq(text.NormalizeTerminalOutput(content)) {
		if out.Len() > 0 {
			out.WriteByte(' ')
			left--
		}
		word = text.TruncateByRune(word, left)
		out.WriteString(word)
		left -= utf8.RuneCountInString(word)
		if left == 0 {
			break
		}
	}
	return out.String()
}

// ToolActivityBrief summarizes a recorded call before its arguments are clipped for display.
func ToolActivityBrief(toolName, rawArgs string, language i18n.Language) string {
	if EmptyToolArguments(rawArgs) {
		switch toolName {
		case "agent_profiles":
			return language.Text("列出可用角色", "List available roles")
		case "task_list":
			return language.Text("列出当前会话的任务", "List tasks in this session")
		default:
			return "—"
		}
	}
	var summary string
	switch toolName {
	case "task", "task_batch":
		args := parseToolArgs(rawArgs)
		detail := args["title"]
		if detail == "" {
			detail = args["description"]
		}
		if detail == "" {
			detail = args["prompt"]
		}
		if detail == "" && toolName == "task_batch" {
			if n := batchItemCount(rawArgs); n > 0 {
				detail = fmt.Sprintf(language.Text("%d 项", "%d items"), n)
			}
		}
		// The activity row knows the available terminal cells after rendering its columns.
		return strings.Join(strings.Fields(text.NormalizeTerminalOutput(taskBrief(args, detail))), " ")
	case "task_list":
		args := parseToolArgs(rawArgs)
		summary = strings.TrimSpace(strings.Join([]string{args["query"], args["status"]}, " "))
		if summary == "" {
			return language.Text("列出当前会话的任务", "List tasks in this session")
		}
	case "task_submit", "task_result", "todo_write", protocol.SubmitResultTool:
		var args struct {
			Title, Prompt, ID, Cursor, Summary string
			Todos                              []struct{ Content string }
		}
		if json.Unmarshal([]byte(rawArgs), &args) != nil {
			break
		}
		switch toolName {
		case protocol.SubmitResultTool:
			summary = args.Summary
		case "task_submit":
			summary = args.Title
			if summary == "" {
				summary = args.Prompt
			}
		case "task_result":
			if args.Cursor != "" {
				return language.Text("读取下一页", "Read next page")
			}
			summary = strings.TrimSpace(language.Text("读取报告", "Read report") + " " + text.TruncateByRune(args.ID, 8))
		case "todo_write":
			if len(args.Todos) > 0 {
				summary = args.Todos[0].Content
				if len(args.Todos) > 1 {
					summary = fmt.Sprintf(language.Text("%d 项待办 · %s", "%d items · %s"), len(args.Todos), summary)
				}
			}
		}
	default:
		summary = ToolBrief(toolName, rawArgs)
	}
	if preview := ActivityPreview(summary); preview != "" {
		return preview
	}
	return language.Text("查看参数详情", "View arguments")
}

// EmptyToolArguments recognizes both empty live input and a recorded empty JSON object.
func EmptyToolArguments(raw string) bool {
	raw = strings.TrimSpace(raw)
	return raw == "" || raw == "null" || (strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}") && strings.TrimSpace(raw[1:len(raw)-1]) == "")
}

// ToolAction returns the normalized sub-action of a tool call, or "" for
// tools without actions.
func ToolAction(toolName, rawArgs string) string {
	if toolName != "process" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(parseToolArgs(rawArgs)["action"]))
}

func processBrief(args map[string]string) string {
	action := strings.ToLower(strings.TrimSpace(args["action"]))
	switch action {
	case "list":
		return "managed processes"
	case "wait", "watch", "stop":
		if task := args["task"]; task != "" {
			return task
		}
		return "managed process"
	default:
		return action
	}
}

// Pair-format values escape backslashes and double quotes only inside quotes.
var unescapeToolValue = strings.NewReplacer(`\\`, `\`, `\"`, `"`)

// parseToolArgs parses tool arguments encoded either as a JSON object or as
// comma-separated key=value pairs.
func parseToolArgs(s string) map[string]string {
	m := make(map[string]string)
	if strings.HasPrefix(strings.TrimSpace(s), "{") {
		var raw map[string]any
		decoder := json.NewDecoder(strings.NewReader(s))
		decoder.UseNumber()
		if err := decoder.Decode(&raw); err == nil && decoder.Decode(new(json.RawMessage)) == io.EOF {
			for k, v := range raw {
				switch t := v.(type) {
				case string:
					m[k] = t
				default:
					m[k] = fmt.Sprint(t)
				}
			}
			return m
		}
	}
	for _, pair := range text.SplitPairs(s) {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) == 2 {
			key, value := strings.TrimSpace(kv[0]), strings.TrimSpace(kv[1])
			if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
				value = unescapeToolValue.Replace(value[1 : len(value)-1])
			}
			m[key] = value
		}
	}
	return m
}

// IsDiffHeaderLine identifies internal edit and write preview headers.
func IsDiffHeaderLine(line string) bool {
	if !strings.HasPrefix(line, "[") || !strings.HasSuffix(line, "]") {
		return false
	}
	return strings.Contains(line, "#") || strings.HasPrefix(line, "[write ")
}
