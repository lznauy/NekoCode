package headless

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nekocode/internal/cleanup"
	"nekocode/internal/stdio"
	"nekocode/runtime/standard"
)

// ParseArgs recognizes the headless mode without consuming TUI/ACP arguments.
func ParseArgs(args []string) (Options, bool, error) {
	options := Options{InputFormat: "text"}
	// A leading role applies to any frontend, including "exec" below.
	if len(args) > 0 && (args[0] == "--role" || strings.HasPrefix(args[0], "--role=")) {
		options.RolePath, args, _ = optionValue(args, false)
		if options.RolePath == "" {
			return options, false, errors.New("--role requires a role ID or file path")
		}
	}
	execMode := len(args) > 0 && args[0] == "exec"
	streamMode, printMode, promptSet := false, execMode, false
	flags := map[string]*bool{
		"--headless":                 &streamMode,
		"--new-if-missing":           &options.NewIfMissing,
		"--include-partial-messages": &options.IncludePartialMessages,
	}
	values := map[string]*string{
		"--role":           &options.RolePath,
		"--attachment-dir": &options.AttachmentDir,
		"--input-format":   &options.InputFormat,
		"--output-format":  &options.OutputFormat,
		"--output-schema":  &options.OutputSchema,
		"--resume":         &options.Resume,
	}
	if execMode {
		args = args[1:]
	} else if selected, err := selectHeadless(args, options.RolePath, flags, values); !selected {
		return options, false, err
	}
	options.InputFormat = ""
	for len(args) > 0 {
		key, _, inline := strings.Cut(args[0], "=")
		var prompt string
		switch {
		case flags[key] != nil:
			if inline {
				return options, true, fmt.Errorf("%s takes no value", key)
			}
			*flags[key] = true
			args = args[1:]
			continue
		case values[key] != nil:
			value, rest, _ := optionValue(args, false)
			if value == "" {
				return options, true, fmt.Errorf("%s requires a value", key)
			}
			if key == "--role" && options.RolePath != "" {
				return options, true, errors.New("duplicate --role")
			}
			if key == "--attachment-dir" && options.AttachmentDir != "" {
				return options, true, errors.New("duplicate --attachment-dir")
			}
			*values[key] = value
			args = rest
			continue
		case key == "-p" || key == "--print":
			printMode = true
			var provided bool
			prompt, args, provided = optionValue(args, true)
			if !provided {
				continue
			}
			if promptSet {
				return options, true, errors.New("expected only one prompt")
			}
		case key == "--":
			if inline || !execMode || promptSet || len(args) != 2 {
				return options, true, errors.New("exec expects one quoted prompt after --")
			}
			prompt, args = args[1], nil
		default:
			if !execMode || promptSet || strings.HasPrefix(args[0], "-") && args[0] != "-" {
				return options, true, fmt.Errorf("unknown headless option or extra argument: %s", args[0])
			}
			prompt, args = args[0], args[1:]
		}
		options.Prompt, promptSet = prompt, true
	}
	err := options.resolveFormats(streamMode, printMode, promptSet)
	return options, true, err
}

// Keep an explicit empty value distinct from a bare -p (read stdin).
func optionValue(args []string, allowStdin bool) (string, []string, bool) {
	_, value, inline := strings.Cut(args[0], "=")
	rest := args[1:]
	if inline {
		return value, rest, true
	}
	if len(rest) > 0 && (!strings.HasPrefix(rest[0], "-") || allowStdin && rest[0] == "-") {
		return rest[0], rest[1:], true
	}
	return "", rest, false
}

// A role alone belongs to the default frontend. Obsolete headless flags
// still select this parser so they fail explicitly instead of opening the TUI.
func selectHeadless(args []string, role string, flags map[string]*bool, values map[string]*string) (bool, error) {
	var err error
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		switch key {
		case "--role":
			err = errors.New("expected --role <id-or-path>")
		case "-p", "--print", "--stream-json", "--verbose":
			return true, nil
		default:
			if flags[key] != nil || values[key] != nil {
				return true, nil
			}
		}
	}
	if role != "" && len(args) > 0 {
		return false, errors.New("unexpected argument after --role")
	}
	return false, err
}

func (options *Options) resolveFormats(streamMode, printMode, promptSet bool) error {
	fallback := "text"
	if streamMode {
		fallback = "stream-json"
	}
	options.InputFormat = cmp.Or(options.InputFormat, fallback)
	output := cmp.Or(options.OutputFormat, fallback)
	if options.InputFormat != "text" && options.InputFormat != "stream-json" {
		return errors.New("input format must be text or stream-json")
	}
	if streamMode {
		if options.InputFormat != "stream-json" {
			return errors.New("--headless requires stream-json input")
		}
		if output != "stream-json" {
			return errors.New("--headless requires stream-json output")
		}
	}
	if output != "text" && output != "json" && output != "stream-json" {
		return errors.New("output format must be text, json or stream-json")
	}
	if output != "stream-json" && options.InputFormat == "stream-json" {
		return errors.New("stream-json input requires stream-json output")
	}
	if promptSet && options.InputFormat == "stream-json" {
		return errors.New("a prompt argument cannot be combined with stream-json input")
	}
	if output == "stream-json" && options.OutputSchema != "" {
		return errors.New("--output-schema requires one-shot text or json output")
	}
	if output != "stream-json" && options.IncludePartialMessages {
		return errors.New("--include-partial-messages requires stream-json output")
	}
	if !printMode && output == "text" && options.OutputSchema == "" {
		return errors.New("text output requires -p, --print or exec")
	}
	if promptSet && options.Prompt == "-" {
		options.Prompt = ""
	} else if promptSet && strings.TrimSpace(options.Prompt) == "" {
		return errors.New("empty prompt")
	}
	if options.NewIfMissing && (options.Resume == "" || output != "stream-json") {
		return errors.New("--new-if-missing requires --resume and stream-json output")
	}
	options.OutputFormat = output
	return nil
}

func RunStdio(ctx context.Context, options Options) error {
	if options.OutputFormat != "" && options.OutputFormat != "stream-json" {
		var err error
		options.schema, err = prepareOnce(ctx, options)
		if err != nil {
			return &ExitError{Code: inputExitCode(err), Err: err}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	var readOnlyRoots []string
	if dir := strings.TrimSpace(options.AttachmentDir); dir != "" {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		dir, err = filepath.Abs(dir)
		if err != nil {
			return fmt.Errorf("resolve --attachment-dir: %w", err)
		}
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("--attachment-dir: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("--attachment-dir %q is not a directory", dir)
		}
		options.AttachmentDir = filepath.Clean(dir)
		readOnlyRoots = append(readOnlyRoots, options.AttachmentDir)
	}
	backend, err := standard.NewWithOptions(standard.Options{
		RolePath:      options.RolePath,
		ReadOnlyRoots: readOnlyRoots,
	})
	if err != nil {
		return err
	}
	defer cleanup.Close(backend)
	return serveStdio(ctx, backend, cwd, options)
}

func serveStdio(ctx context.Context, backend Backend, cwd string, options Options) error {
	in, out, restore, err := stdio.Streams()
	if err != nil {
		return err
	}
	defer restore()
	defer cleanup.Close(in)
	defer cleanup.Close(out)
	if options.OutputFormat != "" && options.OutputFormat != "stream-json" {
		return serveOnce(ctx, in, out, backend, cwd, options)
	}
	if options.InputFormat != "stream-json" && options.Prompt == "" {
		options.Prompt, err = readPrompt(ctx, in)
		if err != nil {
			return err
		}
		if strings.TrimSpace(options.Prompt) == "" {
			return errors.New("empty text input")
		}
	}
	return Serve(ctx, in, out, backend, cwd, options)
}

func readPrompt(ctx context.Context, in io.ReadCloser) (string, error) {
	stop := context.AfterFunc(ctx, func() { _ = in.Close() })
	data, err := io.ReadAll(io.LimitReader(in, maxFrameSize+1))
	stop()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("read prompt: %w", err)
	}
	if len(data) > maxFrameSize {
		return "", errors.New("text input exceeds 8 MiB")
	}
	return string(data), nil
}
