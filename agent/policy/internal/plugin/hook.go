package plugin

import (
	"fmt"
	"strings"
	"time"

	"nekocode/agent/policy/contract"
)

func makePluginHook(spec eventSpec, name, pluginRoot string, eh eventHook) (Hook, error) {
	matcher, err := compileMatcher(eh.Matcher)
	if err != nil {
		return Hook{}, fmt.Errorf("invalid matcher: %w", err)
	}
	var budget time.Duration
	for _, action := range eh.Hooks {
		budget += action.timeout()
	}
	return Hook{
		Name: name, Point: spec.Point,
		SessionScoped: spec.SessionScoped, Once: spec.Once,
		Guard:   eh.Mode == "guard" || (eh.Mode == "" && spec.DefaultGuard),
		Timeout: min(budget, time.Minute),
		On: func(e Event) *Result {
			if e.HookID == "" {
				e.HookID = name
			}
			if !matcher.MatchString(e.Tool) {
				return nil
			}
			if spec.failureOnly && !e.Error && !e.Process.FailedExit() {
				return nil
			}
			if e.Point == "" {
				e.Point = string(spec.Point)
			}
			result := runPluginActions(pluginRoot, spec.Name, e, eh.Hooks)
			if result != nil && eh.Mode == "observer" {
				d, err := contract.Control(*result)
				if err != nil || d.Action != contract.Continue {
					return &Result{Err: fmt.Errorf("observer hook cannot control execution")}
				}
			}
			return result
		},
	}, nil
}

// Every action runs in declaration order. State patches are staged until the
// complete hook result has passed engine validation.
func runPluginActions(pluginRoot, eventType string, event Event, actions []hookAction) *Result {
	event = contract.NormalizeEvent(event)
	event.PluginRoot = pluginRoot
	var results []Result
	for index, action := range actions {
		event.ActionIndex = index
		var result *Result
		var err error
		switch action.Type {
		case "command":
			var output string
			var truncated bool
			output, truncated, err = runPluginCommandEvent(pluginRoot, event, action)
			if err == nil {
				trimmed := strings.TrimSpace(output)
				if truncated && action.OutputFormat != "text" {
					err = fmt.Errorf("command output exceeds %d bytes", maxPluginOutputBytes)
				} else if trimmed != "" {
					if err = validatePluginOutput(action.OutputSchema, trimmed); err == nil {
						if action.OutputFormat != "text" {
							result, err = decodeStructuredResult([]byte(trimmed))
						} else {
							result = &Result{Hints: []Hint{{Type: "plugin_output", Severity: "info", Content: formatPluginOutput(eventType, action.Command, trimmed, truncated)}}}
						}
					}
				}
			}
		case "js":
			result, err = runPluginJS(pluginRoot, event, action)
		default:
			err = fmt.Errorf("unsupported action type %q", action.Type)
		}
		if err != nil {
			return &Result{Err: fmt.Errorf("%s: %w", eventType, err)}
		}
		if result != nil {
			if err := contract.Validate(event.Point, result); err != nil {
				return &Result{Err: err}
			}
			results = append(results, *result)
		}
	}
	switch len(results) {
	case 0:
		return nil
	case 1:
		return &results[0]
	}
	merged, err := contract.Merge(results)
	if err != nil {
		return &Result{Err: err}
	}
	return &merged
}
