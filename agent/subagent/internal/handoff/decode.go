package handoff

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// Decode recognizes a standalone submission and records the effective arguments
// on the call before it enters history. A failed merge leaves the call untouched.
func (cfg Options) Decode(calls []core.ToolCallItem, accompanying string) (protocol.TaskReport, bool, error) {
	for i := range calls {
		call := &calls[i]
		if call.Name != protocol.SubmitResultTool {
			continue
		}
		if len(calls) != 1 {
			return protocol.TaskReport{}, true, fmt.Errorf("%s must be the only tool call in its batch", protocol.SubmitResultTool)
		}
		if cfg.Correction != nil {
			draft, err := cfg.Correction.merge(call.Args)
			if err != nil {
				return protocol.TaskReport{}, true, err
			}
			call.Args = draft
		} else if _, present := call.Args["summary"]; !present && call.Args != nil {
			if summary := cmp.Or(cfg.SavedReport, accompanying); summary != "" {
				call.Args["summary"] = summary
			}
		}
		if err := cfg.validateKeys(call.Args); err != nil {
			return protocol.TaskReport{}, true, fmt.Errorf("%s: %w", protocol.SubmitResultTool, err)
		}
		handoff, errs := decodeHandoff(call.Args)
		if len(errs) != 0 {
			return protocol.TaskReport{}, true, fmt.Errorf("%s: %w", protocol.SubmitResultTool, errs)
		}
		handoff.NextAction = strings.TrimSpace(handoff.NextAction)
		return handoff, true, nil
	}
	return protocol.TaskReport{}, false, nil
}

// Reject out-of-contract submissions before accepting a draft. Never silently
// drop a potential limitation or use an unknown key as a correction path.
func (cfg Options) validateKeys(args map[string]any) error {
	allowed := cfg.properties()
	if err := checkKeys(args, allowed); err != nil {
		return err
	}
	rows, _ := args["verification_checks"].([]any)
	for i, item := range rows {
		row, _ := item.(map[string]any)
		if err := checkKeys(row, allowed["verification_checks"].Items.Properties); err != nil {
			return fmt.Errorf("verification_checks[%d]: %w", i, err)
		}
	}
	return nil
}

func checkKeys(args map[string]any, allowed map[string]types.Property) error {
	var extra []string
	for key := range args {
		if _, ok := allowed[key]; !ok {
			extra = append(extra, fmt.Sprintf("%.64q", key))
		}
	}
	if len(extra) == 0 {
		return nil
	}
	slices.Sort(extra)
	return fmt.Errorf("unsupported fields %s. Use only the declared fields and preserve risks and limitations in summary or check evidence", strings.Join(extra[:min(len(extra), 8)], ", "))
}

func decodeHandoff(args map[string]any) (protocol.TaskReport, fieldErrors) {
	var handoff protocol.TaskReport
	var errs fieldErrors
	add := func(name string, err error) {
		if err != nil {
			errs = append(errs, fieldError{-1, name, err.Error()})
		}
	}
	var err error
	handoff.Summary, err = requiredResultString(args, "summary")
	add("summary", err)
	handoff.Outcome, _ = args["outcome"].(string)
	if raw, ok := args["next_action"]; ok {
		var valid bool
		handoff.NextAction, valid = raw.(string)
		if !valid {
			add("next_action", fmt.Errorf("next_action must be a string"))
		}
	}
	handoff.EvidenceIDs, err = optionalEvidenceIDs(args)
	add("evidence_ids", err)
	// Omitted evidence stays absent in the transcript, including on resume.
	for _, field := range []struct {
		name   string
		target *[]string
	}{
		{"evidence", &handoff.Evidence}, {"files", &handoff.Files}, {"unfinished", &handoff.Unfinished},
	} {
		*field.target, err = optionalResultStrings(args, field.name)
		add(field.name, err)
	}
	var checkErrors fieldErrors
	handoff.Checks, checkErrors = optionalVerificationChecks(args)
	errs = append(errs, checkErrors...)
	if related, conflict := protocol.ValidateHandoffFields(handoff.Outcome, handoff.NextAction, handoff.Unfinished); conflict != nil {
		for _, name := range related {
			if !errs.hasTopLevel(name) {
				add(name, conflict)
			}
		}
	}
	return handoff, errs
}

func requiredResultString(args map[string]any, name string) (string, error) {
	value, ok := args[name].(string)
	value = strings.TrimSpace(value)
	if !ok || value == "" {
		return "", fmt.Errorf("requires a non-empty %s field", name)
	}
	return value, nil
}

func requiredResultStrings(args map[string]any, name string) ([]string, error) {
	raw, ok := args[name].([]any)
	if !ok {
		return nil, fmt.Errorf("requires field %s to be an array", name)
	}
	values := make([]string, 0, len(raw))
	for _, item := range raw {
		value, ok := item.(string)
		// Source evidence can include significant indentation and trailing space.
		trimmed := strings.TrimSpace(value)
		if name != "evidence" {
			value = trimmed
		}
		if !ok || trimmed == "" {
			return nil, fmt.Errorf("requires %s to contain only non-empty strings", name)
		}
		values = append(values, value)
	}
	return values, nil
}

func optionalResultStrings(args map[string]any, name string) ([]string, error) {
	if _, ok := args[name]; !ok {
		return nil, nil
	}
	return requiredResultStrings(args, name)
}
