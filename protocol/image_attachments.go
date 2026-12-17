package protocol

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

type ImageAttachment struct {
	Label string `json:"label"`
	Path  string `json:"path"`
	// Release transfers cleanup of a connector-owned download after successful adoption.
	// It is process-local and is never restored from protocol or session data.
	Release func() `json:"-"`
	// DiscardOnReject transfers a one-shot download to the admitted run even if
	// submission later fails. Retryable drafts keep ownership until adoption.
	DiscardOnReject bool `json:"-"`
}

// ImagePromptPart holds either literal text or a local image path from a client.
type ImagePromptPart struct {
	Text      string
	ImagePath string
}

var imageMarker = regexp.MustCompile(`\[Image #[1-9][0-9]*\]`)

// NumberedImageLabels returns fresh labels in ascending order, skipping markers
// that already appear literally in any of the supplied text blocks.
func NumberedImageLabels(count int, text ...string) []string {
	if count <= 0 {
		return nil
	}
	reserved := make(map[string]bool)
	for _, block := range text {
		for _, label := range imageMarker.FindAllString(block, -1) {
			reserved[label] = true
		}
	}
	labels := make([]string, 0, count)
	for n := 1; len(labels) < count; n++ {
		label := "[Image #" + strconv.Itoa(n) + "]"
		if !reserved[label] {
			labels = append(labels, label)
		}
	}
	return labels
}

// JoinImagePrompt renders ordered content blocks and their attachment bindings.
func JoinImagePrompt(parts []ImagePromptPart) (string, []ImageAttachment) {
	text := make([]string, len(parts))
	var positions []int
	for i, part := range parts {
		text[i] = part.Text
		if part.ImagePath != "" {
			positions = append(positions, i)
		}
	}
	var images []ImageAttachment
	for i, label := range NumberedImageLabels(len(positions), text...) {
		pos := positions[i]
		text[pos] = label
		images = append(images, ImageAttachment{Label: label, Path: parts[pos].ImagePath})
	}
	return strings.Join(text, "\n\n"), images
}

const imageAttachmentsStart = "\n\n<image_attachments>\n"
const imageAttachmentsEnd = "\n</image_attachments>"

const (
	imageAttachmentEnvelopeKind    = "nekocode.image_attachments"
	imageAttachmentEnvelopeVersion = 1
	// imageAttachmentInstruction is used when the model cannot see images
	// natively and must go through the image_understand tool.
	imageAttachmentInstruction = "Use the image_understand tool with the corresponding local path when image contents are needed."
	// imageAttachmentVisionInstruction is used when the active model accepts
	// native image input. It is worded conditionally rather than
	// prohibitively: sessions survive model switches, and a blanket ban
	// would strand a non-vision successor (images stripped, tool banned)
	// with no way to read the images at all. Vision models read the
	// condition as satisfied and answer directly; non-vision models fall
	// through to the tool.
	imageAttachmentVisionInstruction = "These images are delivered natively as image content parts when the active model supports vision. If they are not visible in this request, read them with the image_understand tool using the local paths above."
)

// Persisted v3 sessions can contain either earlier native-image instruction.
const (
	imageAttachmentVisionLegacy       = "These images are also delivered natively as image content parts. Use the image_understand tool with the corresponding local path only when a closer look at a specific image is needed."
	imageAttachmentVisionLegacyDirect = "These images are delivered natively as image content parts; view them directly. Do not call the image_understand tool unless the user explicitly asks for it."
)

const MaxImageAttachments = 8

type imageAttachmentEnvelope struct {
	Kind        string            `json:"kind"`
	Version     int               `json:"version"`
	Images      []ImageAttachment `json:"images"`
	Instruction string            `json:"instruction"`
}

// InputWithImageAttachments adds model-only attachment metadata while the
// visible input remains the user's placeholder text. The envelope is always
// injected — including on vision models — so switching to a non-vision model
// mid-session still leaves every image path reachable. When vision is
// enabled the images are additionally delivered as native content parts.
func InputWithImageAttachments(text string, images []ImageAttachment, vision bool) string {
	valid := ValidImageAttachments(text, images)
	if len(valid) == 0 {
		return text
	}
	instruction := imageAttachmentInstruction
	if vision {
		instruction = imageAttachmentVisionInstruction
	}
	payload, err := json.Marshal(imageAttachmentEnvelope{
		Kind:        imageAttachmentEnvelopeKind,
		Version:     imageAttachmentEnvelopeVersion,
		Images:      valid,
		Instruction: instruction,
	})
	if err != nil {
		return text
	}
	return text + imageAttachmentsStart + string(payload) + imageAttachmentsEnd
}

// BoundTo reports whether this host-supplied attachment has a path and a
// corresponding marker in the user's visible input.
func (image ImageAttachment) BoundTo(text string) bool {
	return strings.TrimSpace(image.Label) != "" && strings.TrimSpace(image.Path) != "" && strings.Contains(text, image.Label)
}

// ValidImageAttachments returns only attachments that can be represented in
// the model input. It is also used by input-accepted events so UI ownership is
// transferred for exactly the files that reached the agent.
func ValidImageAttachments(text string, images []ImageAttachment) []ImageAttachment {
	valid := make([]ImageAttachment, 0, len(images))
	for _, image := range images {
		if len(valid) == MaxImageAttachments {
			break
		}
		if !image.BoundTo(text) {
			continue
		}
		valid = append(valid, image)
	}
	return valid
}

// VisibleInputText removes runtime-added attachment metadata from persisted
// user messages while preserving the placeholders the user saw.
func VisibleInputText(text string) string {
	index := strings.LastIndex(text, imageAttachmentsStart)
	if index < 0 || !strings.HasSuffix(text, imageAttachmentsEnd) {
		return text
	}
	payload := strings.TrimSuffix(text[index+len(imageAttachmentsStart):], imageAttachmentsEnd)
	var envelope imageAttachmentEnvelope
	if json.Unmarshal([]byte(payload), &envelope) != nil ||
		envelope.Kind != imageAttachmentEnvelopeKind ||
		envelope.Version != imageAttachmentEnvelopeVersion ||
		(envelope.Instruction != imageAttachmentInstruction &&
			envelope.Instruction != imageAttachmentVisionInstruction &&
			envelope.Instruction != imageAttachmentVisionLegacy && envelope.Instruction != imageAttachmentVisionLegacyDirect) ||
		len(envelope.Images) == 0 || len(envelope.Images) > MaxImageAttachments {
		return text
	}
	visible := text[:index]
	for _, image := range envelope.Images {
		if !image.BoundTo(visible) {
			return text
		}
	}
	return visible
}
