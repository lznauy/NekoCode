// Package headless implements NekoCode's versioned, bidirectional NDJSON
// protocol for NekoCode hosts. See docs/developers/STREAM_JSON.md for the supported contract.
package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"nekocode/protocol"
	rt "nekocode/runtime"
)

const ProtocolVersion = "nekocode-headless/3"
const maxFrameSize = 8 << 20
const maxQueuedTurns = 32

type Backend interface {
	rt.RunControl
	rt.HumanInteraction
	rt.RunEvents
	WaitRun(context.Context, rt.RunID) error
	CancelRunWithResult(context.Context, rt.RunID) (rt.RunCancellation, error)
	CurrentSessionID() string
	NewSession() (rt.SessionMeta, error)
	ResumeSession(string) error
	CurrentModel() rt.ModelSelection
	PermissionMode() string
}

var _ Backend = (*rt.Runtime)(nil)

type Options struct {
	RolePath               string
	AttachmentDir          string
	OutputFormat           string
	OutputSchema           string
	schema                 *onceSchema
	InputFormat            string
	Prompt                 string
	Resume                 string
	NewIfMissing           bool
	IncludePartialMessages bool
}

type frame struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	OK        bool            `json:"ok,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
}

type userInput struct {
	id     string
	text   string
	images []rt.ImageAttachment
}

func (input userInput) queuedBytes() int {
	size := len(input.text) + len(input.id)
	for _, image := range input.images {
		size += len(image.Label) + len(image.Path)
	}
	return size
}

// user numbers image markers within one user message starting at 1; the marker
// must appear in the message text for the runtime's attachment envelope.
func (f frame) user() (userInput, error) {
	if len(bytes.TrimSpace(f.Content)) == 0 {
		return userInput{}, errors.New("content is required")
	}
	var text string
	var images []rt.ImageAttachment
	if json.Unmarshal(f.Content, &text) == nil {
		// Plain string content: no images possible.
	} else {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Path string `json:"path"`
		}
		dec := json.NewDecoder(bytes.NewReader(f.Content))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&blocks); err != nil || dec.Decode(&struct{}{}) != io.EOF {
			return userInput{}, errors.New("content must be text or content blocks")
		}
		parts := make([]protocol.ImagePromptPart, 0, len(blocks))
		imageCount := 0
		for _, block := range blocks {
			switch block.Type {
			case "text":
				parts = append(parts, protocol.ImagePromptPart{Text: block.Text})
			case "image":
				if strings.TrimSpace(block.Path) == "" {
					return userInput{}, errors.New("image block requires a path")
				}
				if imageCount >= rt.MaxImageAttachments {
					return userInput{}, errors.New("too many image attachments")
				}
				imageCount++
				parts = append(parts, protocol.ImagePromptPart{ImagePath: block.Path})
			default:
				return userInput{}, fmt.Errorf("unsupported content block type %q", block.Type)
			}
		}
		text, images = protocol.JoinImagePrompt(parts)
	}
	if strings.TrimSpace(text) == "" {
		return userInput{}, errors.New("empty user message")
	}
	return userInput{id: f.ID, text: text, images: images}, nil
}

// Management is optional for embedded backends. Runtime implements it and
// reports the actually configured services through its capability manifest.
type Management interface {
	contextReader
	runObserver
	Checkpoints() ([]rt.CheckpointInfo, error)
	ModelOptions() ([]rt.ModelOption, string)
	SelectSessionModel(string, *string) (rt.ModelSelection, error)
	SetFullAccess(bool) error
	ListSessions() []rt.SessionMeta
	SessionMessagesPage(int, int) (rt.SessionMessagePage, error)
	DeleteSession(string) error
	SkillManagementView() rt.SkillManagementView
	ToolNames() []string
	CommandMenu(context.Context, string) (rt.CommandMenu, bool)
	WorkspaceChanges() rt.WorkspaceChanges
	Rewind(context.Context, string) (string, error)
	SteerRun(context.Context, rt.RunID, rt.Input) error
}

// contextReader declares whether a runtime-backed snapshot is configured.
type contextReader interface {
	Capabilities() rt.CapabilityManifest
	// ContextSnapshot reports the active context window's composition. It is
	// read-only, so hosts may poll it while the turn is running.
	ContextSnapshot() rt.ContextSnapshot
}

type runObserver interface {
	// Observation projections shared with the HTTP /observe/* surface. They
	// are read-only and safe during an active run.
	ObservedOverview() rt.ObserveOverview
	ObservedRuns(rt.ObservedRunFilter) []rt.ObservedRunSummary
	ObservedRun(rt.RunID) (rt.ObservedRunDetail, bool)
}

var _ Management = (*rt.Runtime)(nil)
