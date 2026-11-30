package read

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/execution"
	"nekocode/bot/extension/tool/runtime/toolutil"
)

type ReadTool struct {
	toolutil.SafeReadOnlyTool
	ImageUnderstandingUnavailable bool
}

func (t *ReadTool) Name() string { return "read" }
func (t *ReadTool) Description() string {
	return "Read text file contents; images return metadata only, PDFs return metadata and extraction guidance. " + t.imageGuidance() + " Read known workspace-relative or absolute paths directly; batch independent read calls before edit/write to obtain current-version receipts. Use glob to locate it if the path is unknown. Text: up to 500 lines per call, 64 MiB per file. Text output includes [path#TAG] followed by lineNo:content lines. If output is truncated, read a smaller range before editing."
}

func (t *ReadTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "path", Type: "string", Required: true, Description: "File path, relative to the workspace root or absolute."},
		{Name: "startLine", Type: "integer", Description: "First line to read (1-based, default 1)"},
		{Name: "endLine", Type: "integer", Description: "Last line to read (inclusive, >= startLine). At most 500 lines per call, even with an explicit endLine."},
	}
}

const maxReadLines = 500

func (t *ReadTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	path, err := toolutil.RequireStringArg(args, "path")
	if err != nil {
		return core.ToolOutput{}, err
	}
	safePath, err := toolutil.ValidatePathReadableContext(ctx, path)
	if err != nil {
		return core.ToolOutput{}, err
	}
	var output core.ToolOutput
	var textFile bool
	switch strings.ToLower(filepath.Ext(safePath)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		output.Text, err = t.readImage(ctx, safePath)
	case ".pdf":
		output.Text, err = t.readPDF(safePath)
	default:
		textFile = true
		output, err = t.readTextCached(ctx, safePath, args)
	}
	if err == nil && !textFile {
		execution.FileReadsFromContext(ctx).RecordMetadata(safePath)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return output, err
	}
	message := fmt.Sprintf("File not found: %s", safePath)
	if id := execution.FileReadsFromContext(ctx).RecordMissing(safePath, message); id != "" {
		return core.ToolOutput{Text: message, ReadID: id}, nil
	}
	if !textFile {
		return output, err
	}
	message = fmt.Sprintf("File not found: %s", filepath.Base(safePath))
	if names := suggestSimilar(ctx, safePath); len(names) > 0 {
		message += "\nDid you mean one of these?\n  - " + strings.Join(names, "\n  - ")
	}
	return core.ToolOutput{}, errors.New(message)
}
