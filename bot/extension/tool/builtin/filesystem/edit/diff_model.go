package edit

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"nekocode/bot/extension/tool/builtin/diff"
)

const structuredDiffMarker = "EDIT_PREVIEW_JSON_B64 "

type structuredDiff struct {
	Path  string               `json:"path"`
	Lines []structuredDiffLine `json:"lines"`
}

type structuredDiffLine struct {
	Kind   string `json:"kind"`
	LineNo int    `json:"line_no,omitempty"`
	Text   string `json:"text"`
}

// renderEditPreview projects the same hunks into the text and structured views.
func renderEditPreview(path string, hunks []diff.Hunk, replacements int) string {
	text := diff.NoChanges
	if len(hunks) > 0 {
		text = strings.TrimRight(diff.RenderHunks(hunks), "\n")
	}
	if replacements > 0 {
		text = fmt.Sprintf("(%d replacements)\n%s", replacements, text)
	}
	model := structuredDiff{Path: path}
	for _, hunk := range hunks {
		for _, line := range hunk.Lines {
			number := line.OldNo
			if line.Kind == diff.LineAdd {
				number = line.NewNo
			}
			model.Lines = append(model.Lines, structuredDiffLine{Kind: string(line.Kind), LineNo: number, Text: line.Text})
			if line.NoNewline {
				model.Lines = append(model.Lines, structuredDiffLine{Kind: "fold", Text: diff.NoNewlineMarker})
			}
		}
	}
	if len(model.Lines) == 0 {
		return text
	}
	data, err := json.Marshal(model)
	if err != nil {
		return text
	}
	return text + "\n---\n" + structuredDiffMarker + base64.StdEncoding.EncodeToString(data)
}
