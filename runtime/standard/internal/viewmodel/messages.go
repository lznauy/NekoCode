package viewmodel

import (
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/image/webp"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/util/fs"
	textutil "nekocode/util/text"
)

func DisplayMessages(messages []types.Message) []controlruntime.DisplayMessage {
	out, _ := displayMessagePage(messages, 0, -1)
	return out
}

// ReplayMessages keeps public assistant statements and tool results in transcript
// order for append-only clients. Grouped history omits tool-call commentary.
func ReplayMessages(messages []types.Message) []controlruntime.DisplayMessage {
	out, _ := displayMessagePageAt(messages, 0, -1, nil, true)
	return out
}

// DisplayMessagesPage counts visible groups but only materializes the requested
// page. Off-page terminal output and image dimensions are never decoded.
func DisplayMessagesPage(messages []types.Message, offset, limit int) (controlruntime.SessionMessagePage, error) {
	if offset < 0 || limit < 1 || limit > 1000 {
		return controlruntime.SessionMessagePage{}, fmt.Errorf("offset must be within history; limit must be 1..1000")
	}
	out, total := displayMessagePage(messages, offset, limit)
	if offset > total {
		return controlruntime.SessionMessagePage{}, fmt.Errorf("offset must be within history; limit must be 1..1000")
	}
	if total > 0 && out == nil {
		out = []controlruntime.DisplayMessage{}
	}
	next := offset + len(out)
	return controlruntime.SessionMessagePage{Messages: out, NextOffset: next, HasMore: next < total, Total: total}, nil
}

// DisplayMessagesWindow preserves raw positions even when the first tool
// batch has a synthetic assistant header prepended by the history reader.
func DisplayMessagesWindow(messages []types.Message, end int) []controlruntime.DisplayMessage {
	base := end - len(messages)
	out, _ := displayMessagePageAt(messages, 0, -1, &base, false)
	return out
}

func displayMessagePage(messages []types.Message, offset, limit int) ([]controlruntime.DisplayMessage, int) {
	return displayMessagePageAt(messages, offset, limit, nil, false)
}

func displayMessagePageAt(messages []types.Message, offset, limit int, base *int, replay bool) ([]controlruntime.DisplayMessage, int) {
	var out []controlruntime.DisplayMessage
	total := 0
	for i := 0; i < len(messages); {
		m := messages[i]
		materialize := total >= offset && (limit < 0 || len(out) < limit)
		var msg controlruntime.DisplayMessage
		visible := false
		switch m.Role {
		case "user":
			visible = !isInternalMessage(m)
			if materialize && visible {
				msg = controlruntime.DisplayMessage{Role: "user", Content: controlruntime.VisibleInputText(m.Content)}
				if replay {
					for _, image := range m.Images {
						msg.Images = append(msg.Images, controlruntime.ImageRef{Path: image.Path, Width: image.Width, Height: image.Height})
					}
					for _, path := range m.ToolImagePaths {
						msg.Images = append(msg.Images, controlruntime.ImageRef{Path: path})
					}
				}
			}
			i++
		case "assistant":
			var emit func(controlruntime.DisplayMessage)
			if replay {
				roleID := textutil.NormalizeTerminalOutput(m.Actor.ID)
				emit = func(part controlruntime.DisplayMessage) {
					part.Role, part.RoleID = "assistant", roleID
					out = append(out, part)
				}
			}
			msg, i, visible = displayAssistantTurn(messages, i, materialize, emit)
		case "system":
			visible = !isInternalMessage(m)
			if materialize && visible {
				msg = controlruntime.DisplayMessage{Role: "system", Content: m.Content}
			}
			i++
		default:
			i++
		}
		if visible {
			if materialize && !(replay && m.Role == "assistant") {
				if base != nil {
					msg.Sequence = *base + i
				}
				out = append(out, msg)
			}
			total++
		}
	}
	return out, total
}

func displayAssistantTurn(msgs []types.Message, idx int, materialize bool, emit func(controlruntime.DisplayMessage)) (controlruntime.DisplayMessage, int, bool) {
	visible := false
	var contentParts []string
	var blocks []controlruntime.DisplayBlock
	var images []controlruntime.ImageRef
	seenImages := make(map[string]bool)
	type taskIdentity struct {
		childID     string
		resultIndex int // distinct attempts that never acquired a child ID
	}
	tasks := make(map[taskIdentity]types.Message)

	next := idx
	for next < len(msgs) && msgs[next].Role == "assistant" && msgs[next].Actor == msgs[idx].Actor {
		m := msgs[next]
		next++

		if emit != nil || len(m.ToolCalls) == 0 {
			if content := m.PublicAssistantText(); strings.TrimSpace(content) != "" {
				visible = true
				if emit != nil {
					emit(controlruntime.DisplayMessage{Content: content})
				} else if materialize {
					contentParts = append(contentParts, content)
				}
			}
		}
		if len(m.ToolCalls) == 0 {
			continue
		}

		// Call IDs belong to this assistant batch. A later model turn can reuse them.
		calls := make(map[string]types.FunctionCall, len(m.ToolCalls))
		for _, call := range m.ToolCalls {
			if call.ID != "" {
				calls[call.ID] = call.Function
			}
		}
		for next < len(msgs) {
			result := next
			for result < len(msgs) && msgs[result].ContinuesToolBatch() && msgs[result].Role != "tool" {
				result++
			}
			if result == len(msgs) || msgs[result].Role != "tool" {
				break
			}
			next = result
			call := calls[msgs[next].ToolCallID]
			name := call.Name
			if name == "task" {
				visible = true
				if materialize {
					result := msgs[next]
					var args struct {
						ResumeID string `json:"resume_id"`
					}
					_ = json.Unmarshal([]byte(call.Arguments), &args)
					identity := taskIdentity{childID: args.ResumeID}
					text := strings.TrimPrefix(result.Content, "[Subagent returned a partial result]\n")
					if strings.HasPrefix(text, "[Subagent ID: ") {
						if id, _, ok := strings.Cut(strings.TrimPrefix(text, "[Subagent ID: "), "]"); ok {
							identity.childID = id
						}
					}
					if identity.childID == "" {
						identity.resultIndex = next
					}
					tasks[identity] = result
					partial := strings.HasPrefix(result.Content, "[Subagent returned a partial result]")
					if partial {
						blocks = append(blocks, controlruntime.DisplayBlock{CallID: result.ToolCallID, ToolName: "子任务未完成", Content: textutil.NormalizeTerminalOutput(result.Content), IsError: true})
					} else if result.IsError {
						blocks = append(blocks, controlruntime.DisplayBlock{CallID: result.ToolCallID, ToolName: "子任务失败", Content: textutil.NormalizeTerminalOutput(result.Content), IsError: true})
					}
				}
			}
			if materialize {
				blocks, images = appendDisplayToolResult(blocks, images, seenImages, name, call.Arguments, msgs[next])
				if emit != nil && (len(blocks) > 0 || len(images) > 0) {
					emit(controlruntime.DisplayMessage{Blocks: blocks, Images: images})
					blocks, images = nil, nil
					clear(seenImages)
				}
			} else if displayToolOutput(name, msgs[next].IsError) {
				visible = true
			} else if isImageTool(name) && len(appendImageRefs(nil, seenImages, msgs[next].Content, false)) > 0 {
				visible = true
			}
			next++
		}
	}
	if len(tasks) > 0 {
		var completed, partial, failed int
		for _, result := range tasks {
			if strings.HasPrefix(result.Content, "[Subagent returned a partial result]") {
				partial++
			} else if result.IsError {
				failed++
			} else {
				completed++
			}
		}
		var parts []string
		for _, count := range []struct {
			name string
			n    int
		}{{"完成", completed}, {"失败", failed}, {"未完成", partial}} {
			if count.n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", count.name, count.n))
			}
		}
		blocks = append(blocks, controlruntime.DisplayBlock{Summary: true, ToolName: "子任务", Content: strings.Join(parts, " · ")})
		if emit != nil {
			emit(controlruntime.DisplayMessage{Blocks: blocks})
		}
	}

	return controlruntime.DisplayMessage{
		Role:    "assistant",
		RoleID:  textutil.NormalizeTerminalOutput(msgs[idx].Actor.ID),
		Content: strings.Join(contentParts, "\n\n"),
		Blocks:  blocks,
		Images:  images,
	}, next, visible || len(blocks) > 0 || len(images) > 0
}

func displayToolOutput(name string, failed bool) bool {
	// Tasks have their own summary. Interactive tools are displayed by their dialogs.
	switch name {
	case "", "task", "todo_create", "todo_update", "todo_write", "question":
		return false
	}
	return failed || controlruntime.RetainsToolOutput(name)
}

func appendDisplayToolResult(blocks []controlruntime.DisplayBlock, images []controlruntime.ImageRef, seenImages map[string]bool, name, args string, msg types.Message) ([]controlruntime.DisplayBlock, []controlruntime.ImageRef) {
	if displayToolOutput(name, msg.IsError) {
		text := msg.Content
		if name == "shell" {
			text = ToolResultBody(msg)
		}
		if name == "task_batch" && msg.ToolOutput.Path != "" {
			header := core.ArtifactHeader(msg.ToolOutput)
			if !strings.HasPrefix(text, header) {
				text = header + text
			}
		}
		blocks = append(blocks, controlruntime.DisplayBlock{
			ToolName: name, CallID: msg.ToolCallID,
			Args:        args,
			Content:     textutil.NormalizeTerminalOutput(text),
			IsError:     msg.IsError,
			FileChanged: msg.ToolEvidence.FileChanged,
		})
	}
	if isImageTool(name) {
		images = appendImageRefs(images, seenImages, msg.Content, true)
	}
	return blocks, images
}

// ToolResultBody removes only the header for the artifact recorded with this result.
func ToolResultBody(msg types.Message) string {
	if msg.ToolOutput.Path == "" {
		return msg.Content
	}
	return strings.TrimPrefix(msg.Content, core.ArtifactHeader(msg.ToolOutput))
}

func isImageTool(name string) bool {
	return name == "image_gen"
}

func appendImageRefs(refs []controlruntime.ImageRef, seen map[string]bool, output string, dimensions bool) []controlruntime.ImageRef {
	for line := range strings.SplitSeq(output, "\n") {
		path := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "=>"))
		if strings.Contains(path, "://") {
			continue
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		default:
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil || seen[abs] {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		ref := controlruntime.ImageRef{Path: abs}
		if dimensions {
			if dims := readImageDims(abs); dims != nil {
				ref.Width, ref.Height = dims[0], dims[1]
			}
		}
		seen[abs] = true
		refs = append(refs, ref)
	}
	return refs
}

func isInternalMessage(msg types.Message) bool {
	if msg.Role == "user" && !msg.IsConversationUser() {
		return true
	}
	switch msg.Source {
	case types.MessageSourceHint, types.MessageSourceRuntimeEvent, types.MessageSourceRuntimeContext,
		types.MessageSourceContextData, types.MessageSourceSkillWorkflow, types.MessageSourceVolatileTail:
		return true
	}
	return false
}

func readImageDims(path string) []int {
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil
	}
	return []int{cfg.Width, cfg.Height}
}
