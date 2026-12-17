package compose

import (
	"context"
	"errors"
	"fmt"
	"strings"

	js "github.com/buke/quickjs-go"

	"nekocode/internal/secrets"
	"nekocode/tools/compose/internal/table"
	"nekocode/tools/core"
	"nekocode/tools/execution"
)

type outputMode uint8

const (
	inlineOnly outputMode = iota
	allowLargeText
	allowRecords
)

type recordOptions struct {
	mode          outputMode
	state         *execution.ExecutionState
	sources       []execution.RecordSource
	header, label string
}

func (t *Tool) recordOptions(ctx context.Context, args map[string]any) (recordOptions, error) {
	var options recordOptions
	rawSave, explicit := args["save_result"]
	save, valid := rawSave.(bool)
	if explicit && !valid {
		return recordOptions{}, errors.New("save_result must be a boolean")
	}
	if raw, ok := args["record_header"]; ok {
		if !t.AllowRecordReturn {
			return recordOptions{}, errors.New("record_header requires compose_records")
		}
		if explicit && !save {
			return recordOptions{}, errors.New("record_header conflicts with save_result:false")
		}
		save = true
		options.header, valid = raw.(string)
		if !valid {
			return recordOptions{}, errors.New("record_header must be a string")
		}
		if err := table.ValidateHeader(options.header, maxRecordBytes); err != nil {
			return recordOptions{}, err
		}
	}
	if raw, ok := args["record_label"]; ok {
		if !t.AllowRecordReturn || !save {
			return recordOptions{}, errors.New("record_label requires a saved compose record")
		}
		text, valid := raw.(string)
		if !valid || len(text) > 96 || strings.TrimSpace(text) == "" || strings.ContainsAny(text, "\r\n\x00") {
			return recordOptions{}, errors.New("record_label must be a single line up to 96 bytes")
		}
		options.label = secrets.Redact(strings.TrimSpace(text))
	}
	if !save {
		return options, nil
	}
	if t.AllowRecordReturn {
		options.mode = allowRecords
		options.state = execution.ExecutionStateFromContext(ctx)
	} else {
		options.mode = allowLargeText
	}
	return options, nil
}

// Guest getters can dispatch reads while decoding either return field.
// Keep one source list until both fields have been evaluated.
func (o *recordOptions) observeRead(call *core.ToolCallItem, id string) {
	if o.state == nil || call.Name != "read" {
		return
	}
	path, _ := call.Args["path"].(string)
	o.sources = append(o.sources, o.state.Reads.RecordSource(id, path))
}

func (o *recordOptions) install(env *js.Context) error {
	if o.header == "" {
		return nil
	}
	setup := callFunction(env, table.Formatter, env.NewString(o.header))
	defer setup.Free()
	if setup.IsException() {
		return env.Exception()
	}
	return nil
}

// A plain string stays inline unless it exceeds the answer budget. A declared
// table or paired answer always preserves the record, even when short.
func (o *recordOptions) output(ctx context.Context, answer *string, record string, canSearch bool) (core.ToolOutput, error) {
	plain := answer == nil && o.header == ""
	if plain && len(record) <= maxAnswerBytes {
		return core.ToolOutput{Text: record}, nil
	}
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	store := core.OutputStoreFromContext(ctx)
	if store == nil {
		return core.ToolOutput{}, errors.New("compose result store unavailable")
	}
	if plain {
		return savePreview(store, record, canSearch)
	}
	header := o.header
	var validate func(string) error
	var dataRows int
	reordered := false
	if header != "" {
		ordered, err := table.OrderColumns(record, header)
		if err != nil {
			return core.ToolOutput{}, err
		}
		reordered = ordered != record
		record = ordered
		validate = func(content string) error {
			var err error
			dataRows, err = table.Validate(content, header)
			return errors.Join(err, ctx.Err())
		}
	}
	path, err := store.PreserveValidatedOutput(record, validate)
	if err != nil {
		return core.ToolOutput{}, err
	}
	var out core.ToolOutput
	out.Artifact.Path = path
	out.Artifact.SavedRecord = true
	out.Artifact.RecordLabel = o.label
	if len(o.sources) > 0 {
		o.state.TrackRecord(path, o.sources)
		out.Artifact.HasReadSources = true
	}
	if answer == nil {
		out.Text = fmt.Sprintf("Saved TSV. Data rows: %d.", dataRows)
	} else {
		out.Text = *answer
		if reordered {
			out.Text += fmt.Sprintf("\nSaved TSV with %d data rows in record_header column order.", dataRows)
		}
	}
	if canSearch {
		out.Text += "\nFor a follow-up by key, grep the saved record."
	}
	return out, nil
}

func (options *recordOptions) decode(ctx context.Context, env *js.Context, v, previewText *js.Value, canSearch bool) (core.ToolOutput, error) {
	// Decode guest values before persistence. Getters may throw or call tools.
	if options.mode == allowRecords && v.IsObject() {
		answer, err := recordField(env, v, "answer", maxAnswerBytes)
		if err != nil {
			return core.ToolOutput{}, err
		}
		record, err := recordField(env, v, "record", maxRecordBytes)
		if err != nil {
			return core.ToolOutput{}, err
		}
		return options.output(ctx, &answer, record, canSearch)
	}
	if options.label != "" && options.header == "" {
		return core.ToolOutput{}, errors.New("record_label requires {answer, record} or record_header with TSV")
	}
	if !v.IsString() {
		if options.header != "" {
			return core.ToolOutput{}, errors.New("record_header requires a TSV string or {answer, record}")
		}
		return core.ToolOutput{}, errors.New("expected a string from the outer return, e.g. return String(result);")
	}
	if options.mode != inlineOnly {
		s, err := boundedText(v, maxRecordBytes)
		if err != nil {
			return core.ToolOutput{}, fmt.Errorf("cannot save compose result: %w", err)
		}
		return options.output(ctx, nil, s, canSearch)
	}
	s, err := boundedText(v, maxAnswerBytes)
	var tooLarge textLimit
	if errors.As(err, &tooLarge) {
		// Slice inside the VM; copying the full string would defeat the host limit.
		preview := previewText.Execute(v, v)
		defer preview.Free()
		if preview.IsException() {
			return core.ToolOutput{}, env.Exception()
		}
		snippet, previewErr := boundedText(preview, 2048)
		if previewErr != nil {
			return core.ToolOutput{}, err
		}
		return core.ToolOutput{}, fmt.Errorf("%w; program completed. Partial return value (middle omitted): %s", err, snippet)
	}
	return core.ToolOutput{Text: s}, err
}

func recordField(env *js.Context, object *js.Value, name string, limit int) (string, error) {
	value := object.Get(name)
	defer value.Free()
	if value.IsException() {
		return "", env.Exception()
	}
	if !value.IsString() {
		return "", fmt.Errorf("compose %s must be a string", name)
	}
	text, err := boundedText(value, limit)
	if err != nil {
		return "", fmt.Errorf("compose %s: %w", name, err)
	}
	return text, nil
}

func savePreview(store *core.OutputStore, full string, canSearch bool) (core.ToolOutput, error) {
	saved, err := store.BoundOutput(core.ToolOutput{Text: full}, 640)
	if err == nil && saved.Artifact.Path != "" {
		lines := strings.Count(full, "\n")
		if !strings.HasSuffix(full, "\n") {
			lines++
		}
		hint := "Read the referenced result for omitted text."
		if canSearch {
			hint = "For a follow-up by key, use grep with the key as pattern and the Full result file as path."
		}
		saved.Text = fmt.Sprintf("Saved compose return (%d lines). %s\n%s", lines, hint, saved.Text)
	}
	return saved, err
}
