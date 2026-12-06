package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"nekocode/runtime/standard"
	"nekocode/util/stdio"
)

// ParseArgs recognizes the headless mode without consuming TUI/ACP arguments.
func ParseArgs(args []string) (Options, bool, error) {
	options := Options{InputFormat: "text"}
	// A leading role applies to any frontend, including "exec" below.
	if len(args) > 0 {
		if key, value, inline := strings.Cut(args[0], "="); key == "--role" {
			args = args[1:]
			if !inline && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
				value = args[0]
				args = args[1:]
			}
			if value == "" {
				return options, false, errors.New("--role requires a role ID or file path")
			}
			options.RolePath = value
		}
	}
	selected := len(args) > 0 && args[0] == "exec"
	execMode := selected
	if execMode {
		args = args[1:]
	}
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		switch key {
		case "--headless", "--stream-json", "--verbose", "-p", "--print", "--input-format", "--output-format", "--output-schema", "--resume", "--new-if-missing", "--include-partial-messages":
			selected = true
		}
	}
	if !selected {
		if options.RolePath != "" && len(args) > 0 {
			return options, false, errors.New("unexpected argument after --role")
		}
		for _, arg := range args {
			if key, _, _ := strings.Cut(arg, "="); key == "--role" {
				return options, false, errors.New("expected --role <id-or-path>")
			}
		}
		return options, false, nil
	}
	output, streamMode, printMode, promptSet, partial := "", false, execMode, false, false
	inputFormatSet := false
	for i := 0; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		switch key {
		case "--headless":
			if inline {
				return options, true, fmt.Errorf("%s takes no value", key)
			}
			streamMode = true
		case "-p", "--print":
			printMode = true
			if !inline {
				if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") && args[i+1] != "-" {
					continue
				}
				i++
				value = args[i]
			}
			if promptSet {
				return options, true, errors.New("expected only one prompt")
			}
			options.Prompt = value
			promptSet = true
		case "--role", "--input-format", "--output-format", "--resume", "--output-schema":
			if !inline {
				if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
					return options, true, fmt.Errorf("%s requires a value", key)
				}
				i++
				value = args[i]
			}
			if value == "" {
				return options, true, fmt.Errorf("%s requires a value", key)
			}
			switch key {
			case "--role":
				if options.RolePath != "" {
					return options, true, errors.New("duplicate --role")
				}
				options.RolePath = value
			case "--input-format":
				options.InputFormat = value
				inputFormatSet = true
			case "--output-format":
				output = value
			case "--resume":
				options.Resume = value
			case "--output-schema":
				options.OutputSchema = value
			}
		case "--new-if-missing":
			if inline {
				return options, true, errors.New("--new-if-missing takes no value")
			}
			options.NewIfMissing = true
		case "--include-partial-messages":
			if inline {
				return options, true, fmt.Errorf("%s takes no value", key)
			}
			options.IncludePartialMessages = true
			partial = true
		case "--":
			if inline || !execMode || promptSet || i+2 != len(args) {
				return options, true, errors.New("exec expects one quoted prompt after --")
			}
			i++
			options.Prompt = args[i]
			promptSet = true
		default:
			if !execMode || promptSet || strings.HasPrefix(args[i], "-") && args[i] != "-" {
				return options, true, fmt.Errorf("unknown headless option or extra argument: %s", args[i])
			}
			options.Prompt = args[i]
			promptSet = true
		}
	}
	if options.InputFormat != "text" && options.InputFormat != "stream-json" {
		return options, true, errors.New("input format must be text or stream-json")
	}
	if streamMode {
		if inputFormatSet && options.InputFormat != "stream-json" {
			return options, true, errors.New("--headless requires stream-json input")
		}
		if output != "" && output != "stream-json" {
			return options, true, errors.New("--headless requires stream-json output")
		}
		output = "stream-json"
		options.InputFormat = "stream-json"
	}
	if output == "" {
		output = "text"
	}
	if output != "text" && output != "json" && output != "stream-json" {
		return options, true, errors.New("output format must be text, json or stream-json")
	}
	if output != "stream-json" && options.InputFormat == "stream-json" {
		return options, true, errors.New("stream-json input requires stream-json output")
	}
	if promptSet && options.InputFormat == "stream-json" {
		return options, true, errors.New("a prompt argument cannot be combined with stream-json input")
	}
	if output == "stream-json" && options.OutputSchema != "" {
		return options, true, errors.New("--output-schema requires one-shot text or json output")
	}
	if output != "stream-json" && partial {
		return options, true, errors.New("--include-partial-messages requires stream-json output")
	}
	if !printMode && !streamMode && output == "text" && options.OutputSchema == "" {
		return options, true, errors.New("text output requires -p, --print or exec")
	}
	if promptSet && options.Prompt == "-" {
		options.Prompt = ""
	} else if promptSet && strings.TrimSpace(options.Prompt) == "" {
		return options, true, errors.New("empty prompt")
	}
	if options.NewIfMissing && (options.Resume == "" || output != "stream-json") {
		return options, true, errors.New("--new-if-missing requires --resume and stream-json output")
	}
	options.OutputFormat = output
	return options, true, nil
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
	backend, err := standard.NewWithRole(options.RolePath)
	if err != nil {
		return err
	}
	defer backend.Close()
	return serveStdio(ctx, backend, cwd, options)
}

func serveStdio(ctx context.Context, backend Backend, cwd string, options Options) error {
	in, out, restore, err := stdio.Streams()
	if err != nil {
		return err
	}
	defer restore()
	defer in.Close()
	defer out.Close()
	if options.OutputFormat != "" && options.OutputFormat != "stream-json" {
		return serveOnce(ctx, in, out, backend, cwd, options)
	}
	if options.InputFormat != "stream-json" && options.Prompt == "" {
		stop := context.AfterFunc(ctx, func() { _ = in.Close() })
		data, err := io.ReadAll(io.LimitReader(in, maxFrameSize+1))
		stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if len(data) > maxFrameSize {
			return errors.New("text input exceeds 8 MiB")
		}
		options.Prompt = string(data)
		if strings.TrimSpace(options.Prompt) == "" {
			return errors.New("empty text input")
		}
	}
	return Serve(ctx, in, out, backend, cwd, options)
}
