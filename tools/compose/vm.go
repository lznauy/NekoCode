package compose

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	js "github.com/buke/quickjs-go"

	"nekocode/tools/core"
)

func runProgram(ctx context.Context, bridge *core.ComposeBridge, maxCalls int, src string, input *string, options recordOptions) (core.ToolOutput, error) {
	if len(src) == 0 || len(src) > 8192 || strings.ContainsRune(src, 0) {
		return core.ToolOutput{}, errors.New("expected 1–8192 bytes of JavaScript without NUL")
	}
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	vm := js.NewRuntime(js.WithMemoryLimit(16<<20), js.WithMaxStackSize(256<<10), js.WithModuleImport(false), js.WithCanBlock(false))
	if vm == nil {
		return core.ToolOutput{}, errors.New("cannot start compose runtime")
	}
	defer vm.Close()
	vm.SetInterruptHandler(func() int {
		if ctx.Err() != nil {
			return 1
		}
		return 0
	})
	env := vm.NewBareContext()
	if env == nil {
		return core.ToolOutput{}, errors.New("cannot start compose context")
	}
	defer env.Close()
	// A valid standalone script cannot contain an outer return. Compile
	// without running it so a forgotten return costs no child tool calls.
	// QuickJS still validates the actual function body below.
	probe := env.Eval(src, js.EvalFlagStrict(true), js.EvalFlagCompileOnly(true))
	missingReturn := !probe.IsException()
	probe.Free()
	if missingReturn {
		return core.ToolOutput{}, errors.New("missing outer return: use return main(); or return String(result); no tools ran")
	}
	_ = env.Exception()
	previewText := bindTools(ctx, env, bridge, maxCalls, &options)
	defer previewText.Free()
	if previewText.IsException() {
		return core.ToolOutput{}, env.Exception()
	}
	if err := options.install(env); err != nil {
		return core.ToolOutput{}, err
	}
	v := invokeProgram(env, src, input)
	defer v.Free()
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	if v.IsException() {
		err := env.Exception()
		var syntax *js.Error
		if errors.As(err, &syntax) && syntax.Name == "SyntaxError" && strings.Contains(src, "await") {
			return core.ToolOutput{}, fmt.Errorf("%w (compose tool calls return synchronously; call tools.read(...) directly without await)", err)
		}
		return core.ToolOutput{}, err
	}
	return options.decode(ctx, env, v, previewText, bridge.CanSearchResults)
}

// Keep role input out of the JavaScript source, including embedded NULs.
func invokeProgram(env *js.Context, src string, input *string) *js.Value {
	if input == nil {
		return env.Eval("(function(){'use strict';\n" + src + "\n})()")
	}
	return callFunction(env, "(function(input){'use strict';\n"+src+"\n})", env.NewString(*input))
}

// callFunction owns the argument handles, including when compilation fails.
func callFunction(env *js.Context, source string, args ...*js.Value) *js.Value {
	defer func() {
		for _, arg := range args {
			arg.Free()
		}
	}()
	fn := env.Eval(source)
	if fn.IsException() {
		return fn
	}
	defer fn.Free()
	this := env.NewUndefined()
	defer this.Free()
	return fn.Execute(this, args...)
}

//go:embed tools.js
var toolsJS string

// Only trusted methods are installed. Every invocation goes through the
// same host dispatch, including calls from role scripts.
func bindTools(ctx context.Context, env *js.Context, bridge *core.ComposeBridge, maxCalls int, records *recordOptions) *js.Value {
	methods := make(map[string][]string, len(bridge.Methods))
	for name, method := range bridge.Methods {
		methods[name] = method.Positional
	}
	signatures, err := json.Marshal(methods)
	if err != nil {
		return env.ThrowError(err)
	}
	parentID := core.ToolCallIDFromContext(ctx)

	count := 0
	remaining := env.NewFunction(func(env *js.Context, _ *js.Value, _ []*js.Value) *js.Value {
		return env.NewInt32(int32(maxCalls - count))
	})
	dispatch := env.NewFunction(func(env *js.Context, _ *js.Value, argv []*js.Value) *js.Value {
		if len(argv) != 1 || !argv[0].IsString() {
			return env.ThrowTypeError("expected encoded calls")
		}
		raw, err := boundedText(argv[0], 32<<10)
		if err != nil {
			return env.ThrowError(err)
		}
		var calls []struct {
			Tool string
			Args map[string]any
		}
		if err := json.Unmarshal([]byte(raw), &calls); err != nil {
			return env.ThrowError(err)
		}
		if len(calls) == 0 {
			return env.ThrowRangeError("expected at least one call")
		}
		if len(calls) > maxCalls-count {
			return env.ThrowRangeError("%d-call budget: %d used, %d requested. The next compose invocation starts with %d fresh calls. Process a bounded chunk: check tools.remainingCalls() before each unit, return the next index and partial totals, then resume. Stop a first-match search when found.", maxCalls, count, len(calls), maxCalls)
		}
		if err := ctx.Err(); err != nil {
			return env.ThrowError(err)
		}
		items := make([]core.ToolCallItem, len(calls))
		for i, call := range calls {
			method, ok := bridge.Methods[call.Tool]
			if !ok {
				return env.ThrowTypeError("tool unavailable in compose")
			}
			if err := validateInputs(call.Args, method.Parameters); err != nil {
				return env.ThrowError(err)
			}
			items[i] = core.ToolCallItem{FromCompose: true, ID: fmt.Sprintf("%s/%d", parentID, count+i+1), Name: call.Tool, Args: call.Args}
		}
		count += len(items)
		results := bridge.Dispatch(ctx, items)
		type row struct {
			Output *string `json:"output,omitempty"` // Empty output is still a successful result.
			Error  string  `json:"error,omitempty"`
		}
		rows := make([]row, len(results))
		for i := range results {
			result := &results[i]
			if i < len(items) {
				records.observeRead(&items[i], result.ReadID)
			}
			if result.Error != "" {
				rows[i].Error = result.Error
			} else {
				rows[i].Output = new(result.EffectiveOutput())
			}
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return env.ThrowError(err)
		}
		return env.ParseJSON(string(data))
	})
	return callFunction(env, toolsJS, dispatch, remaining, env.NewString(string(signatures)))
}

type textLimit int

func (limit textLimit) Error() string { return fmt.Sprintf("text exceeds %d bytes", int(limit)) }

const (
	maxAnswerBytes = 4096
	maxRecordBytes = 256 << 10
)

// Check length before copying out of the VM. Preserve embedded NULs in results.
func boundedText(v *js.Value, limit int) (string, error) {
	if v.Len() <= int64(limit) {
		units, err := v.ToStringUTF16()
		if err != nil {
			return "", err
		}
		s := string(utf16.Decode(units))
		if len(s) <= limit {
			return s, nil
		}
	}
	return "", textLimit(limit)
}

// Validate only declared top-level fields before any host enrichment, including
// for batch members. JSON inside a method's public args remains method-owned.
func validateInputs(args map[string]any, params []core.Parameter) error {
	for key := range args {
		if !slices.ContainsFunc(params, func(p core.Parameter) bool { return p.Name == key }) {
			return fmt.Errorf("unknown public tool parameter %q", key)
		}
	}
	for i := range params {
		p := &params[i]
		v, ok := args[p.Name]
		if !ok {
			if p.Required {
				return fmt.Errorf("missing %s", p.Name)
			}
			continue
		}
		valid := false
		switch p.Type {
		case "string":
			_, valid = v.(string)
		case "integer":
			n, ok := v.(float64)
			valid = ok && math.Trunc(n) == n
		case "number":
			_, valid = v.(float64)
		case "object":
			_, valid = v.(map[string]any)
		case "array":
			_, valid = v.([]any)
		case "boolean":
			_, valid = v.(bool)
		}
		if !valid {
			return fmt.Errorf("%s must be %s", p.Name, p.Type)
		}
	}
	return nil
}
