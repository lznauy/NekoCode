package edit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"nekocode/internal/secrets"
	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/diff"
	"nekocode/tools/execution"
	"nekocode/tools/filesystem/internal/atomicfile"
	"nekocode/tools/toolutil"
)

// editEchoLimitBytes caps inline echoes of model-authored edits before
// preserving the full diff as an artifact and returning a compact receipt.
// Staying well below core.MaxOutputBytes ensures executor output bounding never
// truncates an edit receipt and silently invalidates its ReadID.
const editEchoLimitBytes = 8 * 1024

type editRequest struct {
	Path       string
	OldString  string
	NewString  string
	ReplaceAll bool
}

type editPlan struct {
	Before           atomicfile.Snapshot
	SafePath         string
	NormalizedBefore string
	NormalizedAfter  string
	RawAfter         string
	Hunks            []editHunk
	MatchKind        string
}

type editHunk struct {
	OldStart int
	OldEnd   int
	NewStart int
	NewEnd   int
}

type textMatch struct {
	Start int
	End   int
	Kind  string
}

const maxMatchExamples = 3

type lineSpan struct {
	StartByte int
	EndByte   int
	Text      string
}

func (t *EditTool) PreviewContext(ctx context.Context, args map[string]any) string {
	path, _ := args["path"].(string)
	if path == "" {
		return ""
	}
	req, err := parseEditRequest(args)
	var plan editPlan
	if err == nil {
		plan, err = buildEditPlan(ctx, req)
	}
	if err != nil {
		return secrets.Redact(fmt.Sprintf("(%s: %v)", filepath.Base(path), err))
	}
	replacements := 0
	if req.ReplaceAll {
		replacements = len(plan.Hunks)
	}
	hunks := diff.PreviewHunks(plan.NormalizedBefore, plan.NormalizedAfter, editTextChangeOptions.Context)
	return renderEditPreview(secrets.Redact(plan.SafePath), hunks, replacements)
}

func (t *EditTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	req, err := parseEditRequest(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	safePath, err := toolutil.ValidatePathWritableContext(ctx, req.Path)
	if err != nil {
		return core.ToolOutput{}, err
	}
	unlock, err := execution.LockFile(ctx, safePath)
	if err != nil {
		return core.ToolOutput{}, err
	}
	defer unlock()
	checked, err := toolutil.ValidatePathWritableContext(ctx, req.Path)
	if err != nil {
		return core.ToolOutput{}, err
	}
	if checked != safePath {
		return core.ToolOutput{}, fmt.Errorf("edit target changed while waiting; retry after reading it")
	}

	req.Path = checked
	plan, err := buildEditPlan(ctx, req)
	if err != nil {
		return core.ToolOutput{}, err
	}
	if plan.SafePath != safePath {
		return core.ToolOutput{}, fmt.Errorf("edit target changed before reading; retry after reading it")
	}
	if err := execution.CheckFileRead(ctx, plan.SafePath, plan.Before.Data); err != nil {
		first := plan.Hunks[0]
		return core.ToolOutput{}, fmt.Errorf("%w; read the first match with startLine=%d, endLine=%d", err, first.OldStart, min(first.OldEnd, first.OldStart+7))
	}
	changed := string(plan.Before.Data) != plan.RawAfter
	if changed {
		publishErr := atomicfile.Replace(plan.SafePath, []byte(plan.RawAfter), plan.Before)
		if publishErr != nil && !errors.Is(publishErr, atomicfile.ErrPublished) {
			return core.ToolOutput{}, fmt.Errorf("failed to write file: %w", publishErr)
		}
		execution.InvalidateFileVersion(ctx, plan.SafePath)
		if publishErr != nil {
			return core.ToolOutput{ChangedPath: plan.SafePath}, publishErr
		}
	}
	newTag := toolutil.ComputeFileHash(plan.NormalizedAfter)
	msg := formatEditResult(plan.SafePath, plan.NormalizedBefore, plan.NormalizedAfter, plan.Hunks, newTag)
	if req.ReplaceAll {
		msg += fmt.Sprintf("\n(%d replacements)", len(plan.Hunks))
	}
	if plan.MatchKind != "exact" {
		msg += fmt.Sprintf("\n(matched via %s)", plan.MatchKind)
	}
	lint := lintFile(plan.SafePath)
	if lint != "" {
		msg += "\n" + lint
	}
	output := core.ToolOutput{Text: msg}
	// Preserve large diffs in OutputStore and return a compact receipt so the
	// shared 16 KiB tool budget never truncates the edit result and revokes
	// its ReadID authorization for subsequent edits on the same file.
	if state := execution.ExecutionStateFromContext(ctx); state != nil && state.OutputStore != nil && len(msg) > editEchoLimitBytes {
		if artifact, err := state.OutputStore.PreserveOutput(msg); err == nil {
			output.Text = formatCompactEditResult(plan.SafePath, newTag, plan.Hunks, req.ReplaceAll, plan.MatchKind, lint)
			output.Artifact = protocol.ToolOutputArtifact{Path: artifact, FullDiff: true}
		}
	}
	if changed {
		output.ChangedPath = plan.SafePath
	}
	output = execution.MutationOutput(ctx, plan.SafePath, []byte(plan.RawAfter), output)
	if output.Artifact.FullDiff {
		output.DisplayDiff = core.LimitOutput(msg, core.MaxOutputBytes-len(output.Render())-1)
	}
	return output, nil
}

func buildEditPlan(ctx context.Context, req editRequest) (editPlan, error) {
	safePath, err := toolutil.ValidatePathReadableContext(ctx, req.Path)
	if err != nil {
		return editPlan{}, err
	}
	beforeFile, err := atomicfile.Read(ctx, safePath)
	if err != nil {
		return editPlan{}, fmt.Errorf("failed to read file: %w", err)
	}
	// Previews do not grant or consume evidence. Execution reuses this plan
	// builder under the target lock and checks the raw bytes before mutation.
	rawText := string(beforeFile.Data)
	before := toolutil.NormalizeToLF(rawText)
	oldString := toolutil.NormalizeToLF(req.OldString)
	newString := toolutil.NormalizeToLF(req.NewString)

	matches, err := findMatches(before, oldString, req.ReplaceAll)
	if err != nil {
		return editPlan{}, err
	}
	after, rawAfter, hunks := applyMatches(rawText, before, newString, matches)
	return editPlan{
		Before:           beforeFile,
		SafePath:         safePath,
		NormalizedBefore: before,
		NormalizedAfter:  after,
		RawAfter:         rawAfter,
		Hunks:            hunks,
		MatchKind:        matches[0].Kind,
	}, nil
}

func parseEditRequest(args map[string]any) (editRequest, error) {
	path, _ := args["path"].(string)
	if path == "" {
		return editRequest{}, fmt.Errorf("path parameter is required")
	}
	oldString, _ := args["oldString"].(string)
	if oldString == "" {
		return editRequest{}, fmt.Errorf("oldString parameter is required")
	}
	newString, err := toolutil.StringArg(args, "newString")
	if err != nil {
		return editRequest{}, err
	}
	replaceAll := false
	if raw, exists := args["replaceAll"]; exists {
		var ok bool
		replaceAll, ok = raw.(bool)
		if !ok {
			return editRequest{}, fmt.Errorf("replaceAll must be a boolean")
		}
	}
	return editRequest{Path: path, OldString: oldString, NewString: newString, ReplaceAll: replaceAll}, nil
}

func findMatches(text, oldString string, replaceAll bool) ([]textMatch, error) {
	if oldString == "" {
		return nil, fmt.Errorf("oldString parameter is required")
	}
	exact := exactMatches(text, oldString, replaceAll)
	if replaceAll {
		if len(exact) == 0 {
			return nil, fmt.Errorf("oldString was not found")
		}
		return exact, nil
	}
	switch len(exact) {
	case 1:
		return exact, nil
	case 0:
		return fallbackMatches(text, oldString)
	default:
		return nil, ambiguousMatchError(text, exact, "oldString", true)
	}
}

func exactMatches(text, needle string, replaceAll bool) []textMatch {
	var matches []textMatch
	offset := 0
	for {
		idx := strings.Index(text[offset:], needle)
		if idx < 0 {
			break
		}
		start := offset + idx
		matches = append(matches, textMatch{Start: start, End: start + len(needle), Kind: "exact"})
		// A single edit must also detect anchors sharing part of the text.
		// Four candidates suffice to display the first three and flag more.
		if replaceAll {
			offset = start + len(needle)
		} else if len(matches) > maxMatchExamples {
			break
		} else {
			offset = start + 1
		}
	}
	return matches
}

func fallbackMatches(text, oldString string) ([]textMatch, error) {
	candidates := []string{
		strings.Trim(oldString, "\n"),
		strings.TrimSpace(oldString),
	}
	seen := map[string]bool{oldString: true}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		matches := exactMatches(text, candidate, false)
		if len(matches) == 1 {
			matches[0].Kind = "trimmed-exact"
			return matches, nil
		}
		if len(matches) > 1 {
			return nil, ambiguousMatchError(text, matches, "oldString fallback", false)
		}
	}
	matches := trimLineMatches(text, oldString)
	switch len(matches) {
	case 1:
		return matches, nil
	case 0:
		return nil, fmt.Errorf("oldString was not found")
	default:
		return nil, ambiguousMatchError(text, matches, "oldString fallback", false)
	}
}

func ambiguousMatchError(text string, matches []textMatch, label string, mentionReplaceAll bool) error {
	var sb strings.Builder
	qualifier := ""
	if matches[0].Kind == "exact" && len(matches) > maxMatchExamples {
		qualifier = "at least "
	}
	fmt.Fprintf(&sb, "%s matched %s%d times:", label, qualifier, len(matches))
	limit := min(len(matches), maxMatchExamples)
	for i := 0; i < limit; i++ {
		lineNo := lineNumberAtOffset(text, matches[i].Start)
		fmt.Fprintf(&sb, "\n- line %d: %s", lineNo, truncateMatchContext(lineAtOffset(text, matches[i].Start), 120))
	}
	if len(matches) > limit {
		fmt.Fprintf(&sb, "\n- ... %s%d more matches", qualifier, len(matches)-limit)
	}
	sb.WriteString("\nInclude more surrounding context to make oldString unique")
	if mentionReplaceAll {
		sb.WriteString(", or set replaceAll=true")
	}
	sb.WriteString(".")
	return fmt.Errorf("%s", sb.String())
}

func trimLineMatches(text, oldString string) []textMatch {
	spans := splitLineSpans(text)
	needleLines := diff.SplitLines(strings.Trim(oldString, "\n"))
	if len(needleLines) == 0 || len(needleLines) > len(spans) {
		return nil
	}
	for i, line := range needleLines {
		needleLines[i] = strings.TrimSpace(line)
	}
	var matches []textMatch
	for start := 0; start+len(needleLines) <= len(spans); start++ {
		ok := true
		for i := range needleLines {
			if strings.TrimSpace(spans[start+i].Text) != needleLines[i] {
				ok = false
				break
			}
		}
		if ok {
			last := spans[start+len(needleLines)-1]
			matches = append(matches, textMatch{
				Start: spans[start].StartByte,
				End:   last.EndByte,
				Kind:  "line-trim",
			})
		}
	}
	return matches
}

func applyMatches(raw, text, replacement string, matches []textMatch) (string, string, []editHunk) {
	var out, rawOut strings.Builder
	out.Grow(len(text))
	rawCursor := 0
	preserveEndings := raw != text
	if preserveEndings {
		rawOut.Grow(len(raw))
	}
	hunks := make([]editHunk, 0, len(matches))
	cursor := 0
	oldLine, newLine := 1, 1
	for _, m := range matches {
		gap := text[cursor:m.Start]
		out.WriteString(gap)
		gapBreaks := strings.Count(gap, "\n")
		oldLine += gapBreaks
		newLine += gapBreaks
		oldSegment := text[m.Start:m.End]
		effectiveReplacement := replacementForMatch(replacement, oldSegment, m)
		oldBreaks := strings.Count(oldSegment, "\n")
		newBreaks := strings.Count(effectiveReplacement, "\n")
		newEnd := lastEditedLine(newLine, newBreaks, effectiveReplacement)
		if effectiveReplacement == "" && deletionChangesLine(text, m) {
			newEnd = newLine
		}
		hunks = append(hunks, editHunk{
			OldStart: oldLine, OldEnd: lastEditedLine(oldLine, oldBreaks, oldSegment),
			NewStart: newLine, NewEnd: newEnd,
		})
		if preserveEndings {
			start := rawCursor + rawPrefixLen(raw[rawCursor:], m.Start-cursor)
			end := start + rawPrefixLen(raw[start:], m.End-m.Start)
			appendRawFragment(&rawOut, raw[rawCursor:start])
			writeRawReplacement(&rawOut, raw, start, end, oldSegment, effectiveReplacement)
			rawCursor = end
		}
		out.WriteString(effectiveReplacement)
		cursor = m.End
		oldLine += oldBreaks
		newLine += newBreaks
	}
	out.WriteString(text[cursor:])
	if preserveEndings {
		appendRawFragment(&rawOut, raw[rawCursor:])
		return out.String(), rawOut.String(), hunks
	}
	return out.String(), out.String(), hunks
}

func deletionChangesLine(text string, m textMatch) bool {
	if m.Start == m.End {
		return false
	}
	// Removing complete lines can consume either their leading or trailing newline.
	if text[m.Start] == '\n' && m.End < len(text) && text[m.End] == '\n' {
		return false
	}
	prefixSurvives := m.Start > 0 && text[m.Start-1] != '\n'
	suffixSurvives := m.End < len(text) && text[m.End-1] != '\n'
	return prefixSurvives || suffixSurvives
}

// A trailing newline ends the current line. Empty text spans no lines.
func lastEditedLine(start, breaks int, segment string) int {
	if segment == "" || strings.HasSuffix(segment, "\n") {
		return start + breaks - 1
	}
	return start + breaks
}

// rawPrefixLen maps a byte offset in LF-normalized text back to file bytes.
func rawPrefixLen(raw string, normalizedBytes int) int {
	end := normalizedBytes
	for i := 0; i < end; i++ {
		if raw[i] == '\r' && i+1 < len(raw) && raw[i+1] == '\n' {
			i++
			end++
		}
	}
	return end
}

func firstEnding(raw string) string {
	i := strings.IndexAny(raw, "\r\n")
	if i < 0 {
		return ""
	}
	if strings.HasPrefix(raw[i:], "\r\n") {
		return "\r\n"
	}
	return raw[i : i+1]
}

// Each fragment starts and ends at a logical character boundary. If a bare
// CR now precedes a separate LF, finish the CR line before appending the LF.
func appendRawFragment(out *strings.Builder, fragment string) {
	if strings.HasPrefix(fragment, "\n") && strings.HasSuffix(out.String(), "\r") {
		out.WriteByte('\n')
	}
	out.WriteString(fragment)
}

func writeRawReplacement(out *strings.Builder, raw string, start, end int, old, replacement string) {
	// Keep common context, including its original line endings, byte-for-byte.
	prefix := 0
	for prefix < len(old) && prefix < len(replacement) && old[prefix] == replacement[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(old)-prefix && suffix < len(replacement)-prefix && old[len(old)-1-suffix] == replacement[len(replacement)-1-suffix] {
		suffix++
	}
	left := start + rawPrefixLen(raw[start:end], prefix)
	right := left + rawPrefixLen(raw[left:end], len(old)-prefix-suffix)
	appendRawFragment(out, raw[start:left])
	middle := replacement[prefix : len(replacement)-suffix]
	replaced := raw[left:right]
	ending := ""
	for {
		line, rest, newline := strings.Cut(middle, "\n")
		appendRawFragment(out, line)
		if !newline {
			break
		}
		if i := strings.IndexAny(replaced, "\r\n"); i >= 0 {
			ending = firstEnding(replaced[i:])
			replaced = replaced[i+len(ending):]
		} else if ending == "" {
			ending = firstEnding(raw[right:])
			if ending == "" {
				// At EOF inherit the preceding line's terminator.
				i := strings.LastIndexAny(raw[:left], "\r\n")
				switch {
				case i < 0:
					ending = "\n"
				case i > 0 && raw[i-1:i+1] == "\r\n":
					ending = "\r\n"
				default:
					ending = raw[i : i+1]
				}
			}
		}
		appendRawFragment(out, ending)
		middle = rest
	}
	appendRawFragment(out, raw[right:end])
}

func replacementForMatch(replacement, oldSegment string, match textMatch) string {
	if match.Kind == "line-trim" && strings.HasSuffix(oldSegment, "\n") && !strings.HasSuffix(replacement, "\n") {
		return replacement + "\n"
	}
	return replacement
}

func splitLineSpans(text string) []lineSpan {
	if text == "" {
		return []lineSpan{{}}
	}
	parts := strings.SplitAfter(text, "\n")
	spans := make([]lineSpan, 0, len(parts))
	offset := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		line := strings.TrimSuffix(part, "\n")
		spans = append(spans, lineSpan{
			StartByte: offset,
			EndByte:   offset + len(part),
			Text:      line,
		})
		offset += len(part)
	}
	return spans
}

func lineNumberAtOffset(text string, offset int) int {
	if offset <= 0 {
		return 1
	}
	if offset > len(text) {
		offset = len(text)
	}
	return strings.Count(text[:offset], "\n") + 1
}

func lineAtOffset(text string, offset int) string {
	if offset < 0 {
		offset = 0
	}
	if offset > len(text) {
		offset = len(text)
	}
	start := strings.LastIndex(text[:offset], "\n") + 1
	endRel := strings.Index(text[offset:], "\n")
	if endRel < 0 {
		return text[start:]
	}
	return text[start : offset+endRel]
}

func truncateMatchContext(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "..."
}
