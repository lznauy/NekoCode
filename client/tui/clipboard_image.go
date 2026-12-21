package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/internal/clipboard"
	"nekocode/internal/attachment"
	controlruntime "nekocode/runtime"
)

type clipboardImageMsg struct {
	scope clipboardScope
	data  []byte
	text  string
	err   error
}

type clipboardScope struct {
	sessionID            string
	sessionGeneration    uint64
	submissionGeneration uint64
	input                *components.Input
	instructions         *components.Input
	draftGeneration      uint64
}

func (m *Model) clipboardScope() clipboardScope {
	scope := clipboardScope{sessionGeneration: m.load.generation, submissionGeneration: m.clipboardGeneration, input: m.Input, draftGeneration: m.Input.DraftGeneration()}
	if p := m.panel; p != nil && p.Action != nil && !p.Busy && !p.Action.Result && !m.state.prompting() {
		scope.instructions = p.Action.Instructions
	}
	scope.sessionID = m.Runtime.CurrentSessionID()
	return scope
}

func (m *Model) readClipboardImage() tea.Cmd {
	// Capture on the event loop, before the asynchronous command starts.
	scope := m.clipboardScope()
	noDataMsg := m.language.Text(
		"剪贴板中没有可读取的图片或文本；请先复制截图，再按 Alt+V",
		"No image or text in clipboard; copy a screenshot and press Alt+V",
	)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		image, text, err := clipboard.ReadPaste(ctx)
		if errors.Is(err, clipboard.ErrNoData) {
			err = errors.New(noDataMsg)
		}
		return clipboardImageMsg{scope: scope, data: image, text: text, err: err}
	}
}

type attachmentSessionRuntime interface {
	CurrentSessionID() string
	NewSession() (controlruntime.SessionMeta, error)
	ImageAttachmentsEnabled() bool
}

func (m *Model) handleClipboardImage(msg clipboardImageMsg) tea.Cmd {
	if msg.scope != m.clipboardScope() {
		return nil
	}
	if msg.scope.instructions != nil {
		if msg.err != nil {
			m.panel.Action.Err = msg.err.Error()
			return nil
		}
		if msg.text == "" {
			m.panel.Action.Err = m.language.Text("请复制文字后重试", "Copy text and try again")
			return nil
		}
		return m.panel.Action.UpdateInput(tea.PasteMsg{Content: msg.text}, m.language, m.readClipboardImage)
	}
	tr := m.language.Text
	if msg.err != nil {
		m.noticeCopy = ""
		m.commandNotice = tr("读取剪贴板图片失败：", "Failed to read clipboard image: ") + msg.err.Error()
		return nil
	}
	if msg.text != "" {
		input, cmd := m.Input.Update(tea.PasteMsg{Content: msg.text})
		m.Input = input
		m.refreshSuggestions()
		return cmd
	}
	if len(msg.data) == 0 {
		return nil
	}
	if m.Input.BrowsingHistory() {
		m.noticeCopy = ""
		m.commandNotice = tr("浏览历史记录时不能粘贴图片，请先按 ↓ 返回当前草稿", "Cannot paste images while browsing history; press ↓ to return to draft")
		return nil
	}
	sessionRuntime, ok := m.Runtime.(attachmentSessionRuntime)
	if !ok {
		m.noticeCopy = ""
		m.commandNotice = tr("当前运行时不支持图片附件", "Image attachments are not supported by this runtime")
		return nil
	}
	if !sessionRuntime.ImageAttachmentsEnabled() {
		m.noticeCopy = ""
		m.commandNotice = tr("当前模型不支持图片且未配置图片理解模型", "Current model does not support images and no vision fallback is configured")
		return nil
	}
	sessionID := sessionRuntime.CurrentSessionID()
	if sessionID == "" {
		meta, err := sessionRuntime.NewSession()
		if err != nil {
			m.noticeCopy = ""
			m.commandNotice = tr("创建图片附件会话失败：", "Failed to create session for image attachment: ") + err.Error()
			return nil
		}
		sessionID = meta.ID
	}
	path, err := attachment.SaveImage(sessionID, msg.data)
	if err != nil {
		m.noticeCopy = ""
		m.commandNotice = tr("保存剪贴板图片失败：", "Failed to save clipboard image: ") + err.Error()
		return nil
	}
	if !m.Input.AddImage(path) {
		_ = attachment.DeleteImage(path)
		m.noticeCopy = ""
		m.commandNotice = fmt.Sprintf(tr("单条消息最多附加 %d 张图片", "At most %d images per message"), controlruntime.MaxImageAttachments)
		return nil
	}
	m.refreshSuggestions()
	m.resizeMessages()
	return nil
}

func inputImageAttachments(images []components.InputImageAttachment) []controlruntime.ImageAttachment {
	out := make([]controlruntime.ImageAttachment, 0, len(images))
	for _, image := range images {
		out = append(out, controlruntime.ImageAttachment{Label: image.Label, Path: image.Path})
	}
	return out
}
