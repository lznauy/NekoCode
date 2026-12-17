package acp

import (
	"encoding/base64"
	"fmt"
	"strings"

	"nekocode/internal/attachment"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// promptContent renders the client's prompt blocks into runtime input.
// Image blocks (base64 data, per the ACP spec) are stored in the session's
// attachment directory named by the validated sessionID
// and referenced from the text via the [Image #N] marker convention shared
// with every other NekoCode entry point.
func promptContent(blocks []contentBlock, sessionID string) (text string, attachments []controlruntime.ImageAttachment, failure *wireError) {
	parts := make([]protocol.ImagePromptPart, 0, len(blocks))
	imageCount := 0
	defer func() {
		if failure != nil {
			for _, part := range parts {
				if part.ImagePath != "" {
					_ = attachment.DeleteImage(part.ImagePath)
				}
			}
		}
	}()
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, protocol.ImagePromptPart{Text: block.Text})
		case "resource_link":
			if block.Name == "" || block.URI == "" {
				return "", nil, rpcError(-32602, "resource_link requires name and uri")
			}
			link := fmt.Sprintf("[%s](%s)", block.Name, block.URI)
			if block.Description != "" {
				link += " — " + block.Description
			}
			parts = append(parts, protocol.ImagePromptPart{Text: link})
		case "image":
			if imageCount >= controlruntime.MaxImageAttachments {
				return "", nil, rpcError(-32602, "too many image attachments")
			}
			if strings.TrimSpace(block.Data) == "" {
				return "", nil, rpcError(-32602, "image block requires base64 data")
			}
			data, err := base64.StdEncoding.DecodeString(block.Data)
			if err != nil {
				return "", nil, rpcError(-32602, "image block data is not valid base64: %v", err)
			}
			if len(data) > attachment.MaxImageBytes {
				return "", nil, rpcError(-32602, "image exceeds the %d-byte attachment limit", attachment.MaxImageBytes)
			}
			stored, err := attachment.SaveImage(sessionID, data)
			if err != nil {
				return "", nil, rpcError(-32000, "store image attachment: %v", err)
			}
			imageCount++
			parts = append(parts, protocol.ImagePromptPart{ImagePath: stored})
		default:
			return "", nil, rpcError(-32602, "unsupported prompt content type %q", block.Type)
		}
	}
	text, attachments = protocol.JoinImagePrompt(parts)
	if strings.TrimSpace(text) == "" {
		return "", nil, rpcError(-32602, "prompt is empty")
	}
	return text, attachments, nil
}

func discardPromptImages(images []controlruntime.ImageAttachment) {
	for _, image := range images {
		_ = attachment.DeleteImage(image.Path)
	}
}
