package token

import (
	replay "nekocode/provider/reasoning"
	"nekocode/provider/types"
)

const asciiCharsPerToken = 4

// EstimateTokens uses a language-aware heuristic: ASCII ≈ 4 chars/token,
// CJK ≈ 1.5 chars/token. Used when API-calibrated counts are unavailable.
// Image tokens are always included: callers without a model context should
// stay on the conservative (higher) side.
func EstimateTokens(msgs []types.Message) int {
	return estimateTokens(msgs, nil, true, false)
}

// EstimateModelTokens estimates the messages as serialized for the active
// model, excluding locally retained reasoning that its replay contract omits.
// Image tokens are charged only when the model receives native image input.
func EstimateModelTokens(msgs []types.Message, reasoning types.ReasoningSettings, vision bool) int {
	return estimateTokens(msgs, &reasoning, vision, false)
}

func estimateTokens(msgs []types.Message, reasoning *types.ReasoningSettings, vision, framing bool) int {
	turnStart := types.ReplayTurnStart(msgs)
	n := 0
	for i := range msgs {
		m := &msgs[i]
		if framing {
			n += 8 + EstimateString(m.ToolCallID)
		}
		n += EstimateString(m.Role)
		n += EstimateString(m.Content)
		if vision {
			for _, image := range m.Images {
				n += EstimateImageTokens(image)
			}
		}
		if len(m.SignedThinking) != 0 && (reasoning == nil || reasoning.Replay == replay.ReplaySigned) {
			for _, block := range m.SignedThinking {
				n += EstimateString(block.Text) + EstimateString(block.Signature)
			}
		} else if reasoning == nil {
			n += EstimateString(m.ReasoningContent)
			n += EstimateString(m.ReasoningSignature)
		} else if content, send := types.ReasoningForRequestInTurn(*m, *reasoning, i >= turnStart); send {
			n += EstimateString(content)
			if reasoning.Replay != replay.ReplaySignedText {
				n += EstimateString(m.ReasoningSignature)
			}
		}
		if reasoning == nil || reasoning.Replay == replay.ReplaySigned {
			for _, block := range m.ReplayBlocks {
				n += EstimateString(block.Data)
			}
		}
		n += EstimateString(m.Name)
		for _, tc := range m.ToolCalls {
			n += EstimateString(tc.ID)
			n += EstimateString(tc.Function.Name)
			n += EstimateString(tc.Function.Arguments)
			n += 8
		}
	}
	return n
}

// EstimateString estimates token count for a single string.
func EstimateString(s string) int {
	var estimate TextEstimate
	estimate.Add(s)
	return estimate.Tokens()
}

// TextEstimate accumulates streamed text before rounding to whole tokens,
// so estimates are independent of how the provider splits the stream.
type TextEstimate struct {
	asciiChars, cjkChars int
}

func (e *TextEstimate) Add(s string) {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF || r >= 0x3040 && r <= 0x30FF || r >= 0xAC00 && r <= 0xD7AF {
			e.cjkChars++
		} else {
			e.asciiChars++
		}
	}
}

func (e TextEstimate) Tokens() int {
	return (e.asciiChars+asciiCharsPerToken-1)/asciiCharsPerToken + (e.cjkChars*2+2)/3
}

// EstimateImageTokens approximates one image's visual-token cost using the
// Anthropic formula (width*height/750), which is also a reasonable proxy for
// OpenAI/Gemini tile pricing. Unknown dimensions fall back to the storage
// compression cap (1568x1568, mirroring util/attachment's storageMaxDimension),
// the largest image native input can carry.
func EstimateImageTokens(image types.MessageImage) int {
	if image.Width <= 0 || image.Height <= 0 {
		return (storageMaxImageDimension * storageMaxImageDimension) / 750
	}
	return (image.Width * image.Height) / 750
}

const storageMaxImageDimension = 1568
