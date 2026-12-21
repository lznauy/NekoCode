package execution

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"nekocode/tools/core"
)

// InvalidateFileVersion retires the old read and cached lines as soon as
// bytes are published, even if a later durability check fails.
func InvalidateFileVersion(ctx context.Context, path string) {
	FileReadsFromContext(ctx).Invalidate(path)
	batchFileVersionsFromContext(ctx).Invalidate(path)
	if cache := FileCacheFromContext(ctx); cache != nil {
		cache.Invalidate(path)
	}
}

// MutationOutput records knowledge of a version produced by this actor. Like a
// read receipt, it grants nothing until its exact result is in the next model
// request. Observe/Invalidate/Reset retain the same delivery and version rules.
func MutationOutput(ctx context.Context, path string, content []byte, output core.ToolOutput) core.ToolOutput {
	// A syntax check on the exact written bytes can satisfy simple JSON edits.
	// Incomplete documents are still writable; the receipt describes the result.
	if strings.EqualFold(filepath.Ext(path), ".json") {
		if utf8.Valid(content) && json.Valid(content) {
			output.Text += "\nJSON syntax: valid."
		} else {
			output.Text += "\nJSON syntax: invalid (file saved)."
		}
	}
	batchFileVersionsFromContext(ctx).Record(path, content)
	output.ReadID = FileReadsFromContext(ctx).Record(path, content, output.Render())
	return output
}
