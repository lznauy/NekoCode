package protocol

import (
	"slices"
	"strings"
	"testing"
)

func TestInputWithImageAttachmentsKeepsVisibleTextSeparate(t *testing.T) {
	visible := "分析这张图 [Image #1]"
	got := InputWithImageAttachments(visible, []ImageAttachment{{
		Label: "[Image #1]",
		Path:  "/tmp/paste.png",
	}}, false)
	if !strings.Contains(got, `"label":"[Image #1]"`) || !strings.Contains(got, `"path":"/tmp/paste.png"`) {
		t.Fatalf("attachment metadata missing: %q", got)
	}
	if restored := VisibleInputText(got); restored != visible {
		t.Fatalf("visible text = %q, want %q", restored, visible)
	}
}

func TestVisionEnvelopeIsStrippableAndDistinguished(t *testing.T) {
	visible := "分析这张图 [Image #1]"
	attachments := []ImageAttachment{{Label: "[Image #1]", Path: "/tmp/paste.png"}}

	toolEnvelope := InputWithImageAttachments(visible, attachments, false)
	visionEnvelope := InputWithImageAttachments(visible, attachments, true)
	if toolEnvelope == visionEnvelope {
		t.Fatal("vision and tool envelopes must differ in instruction")
	}
	// The vision instruction must be conditional, not an invitation: vision
	// models see the images and answer directly, non-vision successors
	// (after a mid-session model switch) fall through to the tool.
	if !strings.Contains(visionEnvelope, "when the active model supports vision") {
		t.Fatal("vision envelope must scope native delivery to vision-capable models")
	}
	if strings.Contains(visionEnvelope, "closer look") {
		t.Fatal("vision envelope must not invite proactive image_understand calls")
	}
	for name, envelope := range map[string]string{"tool": toolEnvelope, "vision": visionEnvelope,
		"v3":        strings.Replace(visionEnvelope, imageAttachmentVisionInstruction, imageAttachmentVisionLegacy, 1),
		"v3-direct": strings.Replace(visionEnvelope, imageAttachmentVisionInstruction, imageAttachmentVisionLegacyDirect, 1)} {
		if restored := VisibleInputText(envelope); restored != visible {
			t.Fatalf("%s envelope visible text = %q, want %q", name, restored, visible)
		}
	}

}

func TestInputWithImageAttachmentsIgnoresIncompleteEntries(t *testing.T) {
	const text = "hello"
	got := InputWithImageAttachments(text, []ImageAttachment{{Label: "[Image #1]"}}, false)
	if got != text {
		t.Fatalf("invalid attachment changed input: %q", got)
	}
}

func TestVisibleInputTextDoesNotStripUserAuthoredMarker(t *testing.T) {
	text := "example\n\n<image_attachments>\nnot runtime metadata\n</image_attachments>"
	if got := VisibleInputText(text); got != text {
		t.Fatalf("user-authored content was stripped: %q", got)
	}
}

func TestVisibleInputTextDoesNotStripUserAuthoredEnvelope(t *testing.T) {
	text := "example [Image #1]" + imageAttachmentsStart + `{"images":[{"label":"[Image #1]","path":"/tmp/example.png"}],"instruction":"user example"}` + imageAttachmentsEnd
	if got := VisibleInputText(text); got != text {
		t.Fatalf("user-authored envelope was stripped: %q", got)
	}
}

func TestNumberedImageLabels(t *testing.T) {
	for _, n := range []int{0, -1} {
		if got := NumberedImageLabels(n); len(got) != 0 {
			t.Fatalf("count %d: %v", n, got)
		}
	}
	got := NumberedImageLabels(3, "[Image #1] [Image #4]", "[Image #2] [Image #4]")
	if !slices.Equal(got, []string{"[Image #3]", "[Image #5]", "[Image #6]"}) {
		t.Fatalf("labels: %v", got)
	}
}

func TestJoinImagePromptPreservesOrderAndBindings(t *testing.T) {
	parts := []ImagePromptPart{{Text: "compare"}, {ImagePath: "a.png"}, {Text: "literal [Image #1]"}, {ImagePath: "b.png"}}
	text, images := JoinImagePrompt(parts)
	if text != "compare\n\n[Image #2]\n\nliteral [Image #1]\n\n[Image #3]" || len(images) != 2 ||
		images[0].Path != "a.png" || images[0].Label != "[Image #2]" ||
		images[1].Path != "b.png" || images[1].Label != "[Image #3]" {
		t.Fatalf("prompt %q, images %+v", text, images)
	}
}
