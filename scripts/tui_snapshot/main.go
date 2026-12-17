// tui_snapshot renders all key TUI components with realistic data into plain-text files.
// Run: go run ./scripts/tui_snapshot
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	components "nekocode/client/tui/components"
	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/message"
	"nekocode/client/tui/components/processing"
	"nekocode/client/tui/styles"
	"nekocode/internal/cleanup"
	controlruntime "nekocode/runtime"
)

var sty = styles.DefaultStyles()

const width = 80

func main() {
	outDir := filepath.Join(os.TempDir(), "tui_snapshots")
	if err := writeSnapshots(outDir); err != nil {
		log.Fatal(err)
	}
	log.Println("Snapshots written to", outDir)
}

func writeSnapshots(outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(outDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("snapshot output must be a directory: %s", outDir)
	}
	staging, err := os.MkdirTemp(outDir, ".render-*")
	if err != nil {
		return err
	}
	defer cleanup.RemoveAll(staging)
	for _, snapshot := range []struct {
		name   string
		render func() string
	}{
		{"confirmations.txt", renderConfirmations},
		{"tool_blocks.txt", renderToolBlocks},
		{"processing.txt", renderProcessingStates},
		{"user_message.txt", renderUserMessage},
		{"assistant_message.txt", renderAssistantWithEdit},
	} {
		path := filepath.Join(staging, snapshot.name)
		if err := os.WriteFile(path, []byte(snapshot.render()), 0644); err != nil {
			return err
		}
		if err := os.Rename(path, filepath.Join(outDir, snapshot.name)); err != nil {
			return err
		}
	}
	return nil
}

func joinSnapshots(parts ...string) string {
	return strings.Join(parts, "\n\n"+strings.Repeat("─", width)+"\n\n")
}

// ── ConfirmBar ───────────────────────────────────────────────────────────────

func renderConfirmations() string {
	return joinSnapshots(
		renderConfirmEdit(),
		renderConfirmBashMassive(),
		renderConfirmPermission(),
		renderConfirmProcessHost(),
		renderConfirmWrite(),
	)
}

func renderConfirmEdit() string {
	cb := components.NewConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("edit"),
		ToolName: "edit",
		Args: map[string]any{
			"path": "tools/filesystem/edit/tool_edit.go",
		},
		Kind: controlruntime.ConfirmKindPermission,
	}, nil)
	return cb.View(width, 40)
}

func renderConfirmBashMassive() string {
	cb := components.NewConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("shell"),
		ToolName: "shell",
		Args: map[string]any{
			"command": `python3 << 'PYEOF'
import sys, json, os
from datetime import datetime
from pathlib import Path

def process_data(input_path, output_path):
    with open(input_path) as f:
        data = json.load(f)
    results = []
    for item in data.get("records", []):
        if item.get("status") == "active" and item.get("score", 0) > 50:
            normalized = {
                "id": item["id"],
                "name": item["name"].strip().title(),
                "score": item["score"],
                "processed_at": datetime.now().isoformat(),
            }
            results.append(normalized)
    results.sort(key=lambda x: x["score"], reverse=True)
    with open(output_path, "w") as f:
        json.dump(results, f, indent=2)
    print(f"Processed {len(results)} active records to {output_path}")

if __name__ == "__main__":
    process_data("/tmp/input.json", "/tmp/output.json")
PYEOF`,
		},
		Kind: controlruntime.ConfirmKindPermission,
	}, nil)
	return cb.View(width, 80)
}

func renderConfirmPermission() string {
	cb := components.NewConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": "go test ./...",
		},
		Kind: controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Reason:       "command requests sandbox profile: net.outbound, fs.write.path",
			Capabilities: []string{"net.outbound", "fs.write.path"},
			Scope:        controlruntime.ApprovalScopeProject,
			Workspace:    "/home/user/project",
			Sandbox:      "native",
			WritePaths:   []string{"/home/user/.cache"},
			Combined:     true,
		}).WithDecisionOptions("shell"),
	}, nil)
	return cb.View(width, 40)
}

func renderConfirmProcessHost() string {
	cb := components.NewConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": `echo "喵~ bash 命令测试成功！当前工作目录: $(pwd)" && date`,
		},
		Kind: controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Reason:       "command requests unsandboxed host execution",
			Capabilities: []string{"process.host"},
			Scope:        controlruntime.ApprovalScopeOnce,
			Workspace:    "/home/lznauy/precode/NekoCode",
			Sandbox:      "native",
		}).WithDecisionOptions("shell"),
	}, nil)
	return cb.View(width, 40)
}

func renderConfirmWrite() string {
	cb := components.NewConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("write"),
		ToolName: "write",
		Args: map[string]any{
			"path": "/tmp/nekocode/generated_report.md",
		},
		Kind: controlruntime.ConfirmKindPermission,
	}, nil)
	return cb.View(width, 40)
}

// ── Tool Blocks ─────────────────────────────────────────────────────────────

func renderToolBlocks() string {
	return block.RenderTools([]block.ContentBlock{
		{
			Type:     block.BlockTool,
			ToolName: "edit",
			ToolArgs: "tool_edit.go",
			Content:  "[tools/filesystem/edit/tool_edit.go#C5E8]\n 318:    fmt.Println(\"Alice active:\", alice.Active)\n-318:    fmt.Println(\"Alice active:\", alice.Active)\n+319:    fmt.Println(\"Alice active status:\", alice.Active)",
			Done:     true,
		},
		{
			Type:     block.BlockTool,
			ToolName: "shell",
			ToolArgs: "git status --short client/tui/components/block/block_render.go client/tui/components/block/block_tool.go client/tui/components/block/block_tool_test.go client/tui/styles/colors.go client/tui/components/processing/processing_test.go",
			Content:  " M client/tui/components/block/block_render.go\n M client/tui/components/block/block_tool.go\n M client/tui/components/block/block_tool_test.go\n M client/tui/components/processing/processing_test.go\n M client/tui/styles/colors.go",
			Done:     true,
		},
		{
			Type:     block.BlockTool,
			ToolName: "write",
			ToolArgs: "/tmp/nekocode/testing/report.json",
			Content:  "(wrote 1234 bytes)",
			Done:     true,
		},
		{
			Type:     block.BlockTool,
			ToolName: "read",
			ToolArgs: "main.go 1-50",
			Content:  "[main.go#A1B2]\n1:package main\n2:\n3:import (\n4:\t\"fmt\"\n5:\t\"os\"\n6:)\n7:\n8:func main() {\n9:\tfmt.Println(\"hello\")\n10:}",
			Done:     true,
		},
	}, width-10, &sty)
}

// ── ProcessingItem ──────────────────────────────────────────────────────────

func renderProcessingStates() string {
	return joinSnapshots(
		renderProcessingIdle(),
		renderProcessingActive(),
		renderProcessingSubAgent(),
	)
}

func renderProcessingActive() string {
	p := processing.NewProcessingItem(&sty)
	p.SetSpinnerView("⠋")
	p.SetStatusText("Running edit tool_edit.go (3.2s)")
	p.SetLiveOutputTokens(890)
	p.SetSkill("refactor")

	// Task list
	p.SetTodos([]controlruntime.TodoItem{
		{Status: "completed", Content: "分析代码结构"},
		{Status: "in_progress", Content: "修改edit工具"},
		{Status: "completed", Content: "添加snapshot测试"},
		{Status: "completed", Content: "更新文档"},
		{Status: "pending", Content: "运行测试"},
	}, "")

	// Activity tools
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "read", ToolArgs: "tool_edit.go 1-100",
		Content: "[tool_edit.go#A1B2]\n1:package builtin\n...", Done: true,
	})
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "grep", ToolArgs: "Description tool_edit.go",
		Content: "120:    desc := \"Edit text in files...\"", Done: true,
	})
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "read", ToolArgs: "tool_edit_test.go 1-80",
		Content: "[tool_edit_test.go#C3D4]\n1:package builtin\n...", Done: true,
	})

	// Changes (edit) — formatHunkDiff format
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "edit", ToolArgs: "tool_edit.go",
		Content: "[tool_edit.go#E5F6]\n 318:    fmt.Println(\"Alice active:\", alice.Active)\n-318:    fmt.Println(\"Alice active:\", alice.Active)\n+319:    fmt.Println(\"Alice active status:\", alice.Active)", Done: true,
	})

	p.AppendThinkingText("Let me update the Description to be more precise and merge overlapping rules...\nThe current description is 121 lines, target ~100.")
	p.AppendStreamText("Updated Description() to 103 lines. Removed QUICK-START duplicate, merged anti-patterns into RULES.")

	return p.Render(width)
}

func renderProcessingIdle() string {
	p := processing.NewProcessingItem(&sty)
	p.SetSpinnerView("⠿")
	p.SetStatusText("Thinking (0.8s)")
	p.SetLiveOutputTokens(0)

	p.AppendThinkingText("Analyzing the codebase structure...\nFound 3 files that need modification.\nThe edit tool Description is too verbose.")

	return p.Render(width)
}

// ── Sub-Agent Processing ────────────────────────────────────────────────────

func renderProcessingSubAgent() string {
	p := processing.NewProcessingItem(&sty)
	p.SetSpinnerView("⠋")
	p.SetStatusText("Running task(explore) + task(coder) (12.5s)")
	p.SetLiveOutputTokens(2890)
	p.SetSkill("refactor")

	// Register two active sub-agents in header
	p.AddSubAgent("a1b2", "explore", 0) // red: #e57373
	p.AddSubAgent("c3d4", "coder", 3)   // orange: #ffb74d

	// Task list
	p.SetTodos([]controlruntime.TodoItem{
		{Status: "completed", Content: "分析代码结构"},
		{Status: "in_progress", Content: "修改edit工具"},
		{Status: "completed", Content: "重构run_exec.go"},
	}, "")

	// Main agent tools (teal)
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "read", ToolArgs: "run_exec.go 1-100",
		Content: "[run_exec.go#A1B2]\n1:package agent\n...", Done: true,
	})
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "task", ToolArgs: "explore + check, edit logic audit",
		Content: "Sub-agent explore completed: found 3 issues in run_exec.go", Done: true,
	})

	// Sub-agent explore tools (red #e57373)
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "read", ToolArgs: "run_exec.go 50-120",
		Content: "[run_exec.go#C3D4]\n50:func (a *Agent)...", Done: true,
		SubID: "a1b2", SubColor: 0,
	})
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "grep", ToolArgs: "executeAndFeedback .",
		Content: "53:func (a *Agent) executeAndFeedback(calls...", Done: true,
		SubID: "a1b2", SubColor: 0,
	})

	// Sub-agent coder tools (orange #ffb74d)
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "read", ToolArgs: "subslot.go 1-60",
		Content: "[subslot.go#E5F6]\n1:package agent\n...", Done: true,
		SubID: "c3d4", SubColor: 3,
	})
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "edit", ToolArgs: "run_exec.go",
		Content: "[run_exec.go#G7H8]\n 82:    // Execute allowed tools\n-82:    // Execute allowed tools\n+82:    // Sub-agent lifecycle: inject callbacks", Done: true,
		SubID: "c3d4", SubColor: 3,
	})

	// Main agent continues
	p.AddToolBlock(block.ContentBlock{
		Type: block.BlockTool, ToolName: "shell", ToolArgs: "go test ./agent/...",
		Content: "ok      nekocode/agent      0.456s", Done: true,
	})

	p.AppendThinkingText("Sub-agent explore found 3 issues, coder applied the fix. Reviewing the diff...")
	p.AppendStreamText("All sub-agents completed. run_exec.go now has proper sub-agent lifecycle management.")

	return p.Render(width)
}

// ── AssistantMessageItem ────────────────────────────────────────────────────

func renderUserMessage() string {
	m := message.NewUserMessageItem(&sty, "请通过 tui_snapshot 看看用户消息框的渲染，用户消息需要整行灰色背景，并且多行内容要和提示符对齐。")
	return m.Render(width)
}

func renderAssistantWithEdit() string {
	m := message.NewAssistantMessageItem(&sty, "I've updated the Description() method to be more concise. The key changes:\n\n- Removed QUICK-START section (duplicated HEADER+EXAMPLE)\n- Merged anti-pattern #1 into RULES\n- Compressed from 121 to 103 lines\n\nThe tool still describes all operations clearly.")
	m.SetBlocks([]block.ContentBlock{
		{
			Type: block.BlockTool, ToolName: "edit", ToolArgs: "tool_edit.go",
			Content: "[tools/filesystem/edit/tool_edit.go#C5E8]\n 120:    desc := \"Edit text in files using simple replacements...\"\n-120:    desc := \"Edit text in files using simple replacements...\"\n+121:    desc := \"Edit files using oldString/newString content anchors...\"\n 125:    maxTokens := 5000\n-125:    maxTokens := 5000\n+126:    maxTokens := 8000", Done: true,
		},
		{
			Type:     block.BlockTool,
			ToolName: "shell",
			ToolArgs: `echo "Hello from bash! Current directory: $(pwd)" && date`,
			Content:  "Hello from bash! Current directory: /home/lznauy/precode/NekoCode\nFri Jul  3 00:41:48 CST 2026",
			Done:     true,
		},
	})
	m.SetFooter("Duration: 4.2s  ↑1.8k ↓312")
	return m.Render(width)
}
