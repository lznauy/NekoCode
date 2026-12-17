package viewmodel

import (
	"strings"

	"nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/session"
)

func Model(model config.ModelConfig) api.ModelSelection {
	return api.ModelSelection{
		Provider: model.Provider, Model: model.Model, ReasoningEffort: model.ReasoningEffort,
	}
}

func SessionMetas(list []session.Meta) []api.SessionMeta {
	out := make([]api.SessionMeta, 0, len(list))
	for _, meta := range list {
		out = append(out, SessionMeta(meta))
	}
	return out
}

func SessionMeta(meta session.Meta) api.SessionMeta {
	return api.SessionMeta{
		ID: meta.ID, Name: meta.Name, CWD: meta.CWD, CreatedAt: meta.CreatedAt,
		UpdatedAt: meta.UpdatedAt, MsgCount: meta.MsgCount,
		ForkedFrom: meta.ForkedFrom, ForkSourceDeleted: meta.ForkSourceDeleted,
	}
}

func SessionSnapshot(snapshot *session.Snapshot) api.SessionMeta {
	if snapshot == nil {
		return api.SessionMeta{}
	}
	return api.SessionMeta{
		ID: snapshot.ID, Name: snapshot.Name, CWD: snapshot.CWD,
		CreatedAt: snapshot.CreatedAt, UpdatedAt: snapshot.UpdatedAt,
		MsgCount: len(snapshot.Messages), ForkedFrom: snapshot.ForkedFrom,
	}
}

func Memory(scope api.MemoryScope, path, content string) api.MemoryView {
	content = strings.TrimSpace(content)
	if scope == "" {
		scope = api.MemoryScopeProject
	}
	return api.MemoryView{
		Scope:    scope,
		Path:     path,
		Content:  content,
		Sections: memorySections(content),
		Empty:    content == "",
	}
}

func memorySections(content string) []api.MemorySection {
	sections := []api.MemorySection{
		{Key: "tech_stack", Title: "## Tech Stack", Empty: true},
		{Key: "active_goals", Title: "## Active Goals", Empty: true},
		{Key: "completed_tasks", Title: "## Completed Tasks", Empty: true},
		{Key: "architecture_map", Title: "## Key Architecture Map", Empty: true},
		{Key: "preferences", Title: "## User Preferences", Empty: true},
	}
	byTitle := make(map[string]int, len(sections))
	for i, section := range sections {
		byTitle[section.Title] = i
	}

	current := -1
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "[Project Memory]" {
			continue
		}
		if index, ok := byTitle[trimmed]; ok {
			current = index
			continue
		}
		if current < 0 {
			continue
		}
		if sections[current].Content != "" {
			sections[current].Content += "\n"
		}
		sections[current].Content += line
	}
	for i := range sections {
		sections[i].Content = strings.TrimSpace(sections[i].Content)
		sections[i].Empty = sections[i].Content == ""
	}
	return sections
}

func ContextSnapshot(report contextmgr.ContextReport) protocol.ContextSnapshot {
	used := report.SystemPrompt + report.ToolDefTokens + report.TodoText + report.SkillList + report.Memory + report.Archive + report.Messages
	free := max(report.Budget-used, 0)
	percentUsed := 0.0
	if report.Budget > 0 {
		percentUsed = min(float64(used)/float64(report.Budget), 1)
	}

	return protocol.ContextSnapshot{
		Budget: report.Budget, Used: used, Free: free, PercentUsed: percentUsed,
		SystemPrompt: report.SystemPrompt, ToolDefTokens: report.ToolDefTokens,
		TodoText: report.TodoText, SkillList: report.SkillList, MessageTokens: report.Messages,
		ToolDefCount: report.ToolDefCount,
		MessageCount: report.UserMessages + report.AssistantMsgs + report.ToolResults,
		UserMessages: report.UserMessages, AssistantMsgs: report.AssistantMsgs,
		ToolResults: report.ToolResults, Archived: report.Archived,
		CompactCount: report.CompactCount, CompactionThreshold: report.CompactionThreshold,
		TrimCount:      report.TrimCount,
		CacheHitTokens: report.CacheHitTokens, CacheMissTokens: report.CacheMissTokens,
		CacheHitRatio: report.CacheHitRatio, SubCount: report.SubCount,
		SubTokens: report.SubTokens, SubCacheHit: report.SubCacheHit,
		SubCacheMiss: report.SubCacheMiss,
		Segments: []protocol.ContextSegment{
			{Key: "system", Label: "系统提示", Tokens: report.SystemPrompt, Tone: "muted"},
			{Key: "tools", Label: "工具定义", Tokens: report.ToolDefTokens, Tone: "blue"},
			{Key: "todo", Label: "待办", Tokens: report.TodoText, Tone: "orange"},
			{Key: "skills", Label: "Skills", Tokens: report.SkillList, Tone: "yellow"},
			{Key: "memory", Label: "Memory", Tokens: report.Memory, Tone: "muted"},
			{Key: "archive", Label: "归档摘要", Tokens: report.Archive, Tone: "muted"},
			{Key: "messages", Label: "对话消息", Tokens: report.Messages, Tone: "violet"},
			{Key: "free", Label: "剩余", Tokens: free, Tone: "free"},
		},
	}
}
