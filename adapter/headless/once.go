package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"nekocode/internal/fs"
	rt "nekocode/runtime"
)

// ExitError carries the process status for the one-shot command.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

// ExitCode maps command errors to stable shell statuses.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var status *ExitError
	if errors.As(err, &status) {
		return status.Code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 130
	}
	return 1
}

type onceSchema struct {
	instruction string
	resolved    *jsonschema.Schema
}

func prepareOnce(ctx context.Context, options Options) (*onceSchema, error) {
	if options.OutputSchema == "" {
		return nil, nil
	}
	data, err := fs.ReadRegularFile(ctx, options.OutputSchema, 1<<20)
	switch {
	case errors.Is(err, fs.ErrNotRegular):
		return nil, errors.New("output schema must be a regular file")
	case errors.Is(err, fs.ErrFileTooLarge):
		return nil, errors.New("output schema exceeds 1 MiB")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("output schema: %w", err)
	}

	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("output schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(localSchemaOnly{})
	compiler.AssertFormat()
	const resource = "https://nekocode.invalid/output-schema.json"
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, fmt.Errorf("output schema: %w", err)
	}
	resolved, err := compiler.Compile(resource)
	if err != nil {
		return nil, fmt.Errorf("output schema: %w", err)
	}

	instruction := "\n\nReturn your final answer as exactly one JSON value matching the following JSON Schema. Do not use Markdown fences or include commentary outside the JSON.\n" + string(data)
	return &onceSchema{instruction: instruction, resolved: resolved}, nil
}

// Only the supplied document and built-in meta-schemas may be resolved.
type localSchemaOnly struct{}

func (localSchemaOnly) Load(string) (any, error) {
	return nil, errors.New("external schema references are unsupported; use local #/$defs references")
}

func (schema *onceSchema) validate(text string) error {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return fmt.Errorf("final output is not JSON: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("final output must contain exactly one JSON value")
	}
	if err := schema.resolved.Validate(value); err != nil {
		return fmt.Errorf("final output does not match schema: %w", err)
	}
	return nil
}

func serveOnce(ctx context.Context, in io.ReadCloser, out io.WriteCloser, backend Backend, cwd string, options Options) error {
	if backend == nil {
		return errors.New("headless: nil backend")
	}
	schema := options.schema
	if schema == nil {
		var err error
		schema, err = prepareOnce(ctx, options)
		if err != nil {
			return &ExitError{Code: inputExitCode(err), Err: err}
		}
	}
	prompt := options.Prompt
	if prompt == "" {
		var err error
		prompt, err = readPrompt(ctx, in)
		if err != nil {
			return &ExitError{Code: inputExitCode(err), Err: err}
		}
	}
	if strings.TrimSpace(prompt) == "" {
		return &ExitError{Code: 2, Err: errors.New("empty prompt")}
	}
	if len(prompt) > maxFrameSize {
		return &ExitError{Code: 2, Err: errors.New("text input exceeds 8 MiB")}
	}
	if schema != nil && len(prompt)+len(schema.instruction) > maxFrameSize {
		return &ExitError{Code: 2, Err: errors.New("prompt and output schema together exceed 8 MiB")}
	}
	options.Prompt = prompt
	options.schema = schema
	s := server{backend: backend, cwd: cwd, options: options}
	err := s.runSession(ctx)
	result, err := s.onceResult(ctx, err)
	// Duplicate stdio handles can be closed on cancellation to unblock pipe
	// backpressure. The process-wide originals remain owned by the CLI.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	if options.OutputFormat == "json" {
		// MultiWriter reports short writes, which Encoder otherwise treats as success.
		if writeErr := json.NewEncoder(io.MultiWriter(out)).Encode(result); writeErr != nil {
			err = errors.Join(err, writeErr)
		}
	} else if err == nil {
		text, _ := result["result"].(string)
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		n, writeErr := io.WriteString(out, text)
		if writeErr == nil && n != len(text) {
			writeErr = io.ErrShortWrite
		}
		if writeErr != nil {
			err = writeErr
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return &ExitError{Code: ExitCode(err), Err: err}
	}
	return nil
}

// The result comes directly from the same terminal event as the streaming
// frame. Runtime errors retain their original details unless cancelled.
func (s *server) onceResult(ctx context.Context, err error) (map[string]any, error) {
	result, backend := s.final, s.backend
	if result == nil {
		if err == nil {
			err = errors.New("run ended without a final result")
		}
		result = map[string]any{"type": "result", "result": "", "session_id": backend.CurrentSessionID()}
	}
	runtimeFailed := err == nil && result["is_error"] == true
	if runtimeFailed {
		if result["subtype"] == "error_cancelled" {
			err = context.Canceled
		} else {
			err = fmt.Errorf("run failed (%v)", result["subtype"])
			if details, ok := result["errors"].([]string); ok && len(details) > 0 {
				err = fmt.Errorf("%w: %v", err, details[0])
			}
		}
	}
	// A handled local command publishes its reply as a system message. The
	// run snapshot retains that reply even when the terminal frame is empty.
	if err == nil && result["result"] == "" {
		if reader, ok := backend.(interface {
			LookupRun(rt.RunID) (rt.RunSnapshot, bool)
		}); ok {
			id, _ := result["run_id"].(string)
			if run, ok := reader.LookupRun(rt.RunID(id)); ok && !run.InputAccepted && run.Status == rt.RunDone {
				result["result"] = run.Output
			}
		}
	}
	outputValidationFailed := false
	if schema := s.options.schema; err == nil && schema != nil {
		text, _ := result["result"].(string)
		if err = schema.validate(text); err != nil {
			outputValidationFailed = true
		} else {
			result["structured_output"] = json.RawMessage(text)
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		result["is_error"] = true
		if !runtimeFailed || result["errors"] == nil || ctx.Err() != nil {
			result["errors"] = []string{err.Error()}
		}
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), result["subtype"] == "error_cancelled":
			result["subtype"] = "error_cancelled"
		case outputValidationFailed:
			result["subtype"] = "error_output_validation"
		case result["subtype"] == nil, result["subtype"] == "success":
			result["subtype"] = "error_during_execution"
		}
	} else {
		result["is_error"] = false
	}
	return result, err
}

func inputExitCode(err error) int {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 130
	}
	return 2
}
