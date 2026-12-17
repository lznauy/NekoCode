// Package handoff owns the worker report tool, its validation and draft repairs.
package handoff

import (
	"fmt"

	"nekocode/protocol"
	"nekocode/provider/types"
)

const MaxEvidenceIDs = 16

type Options struct {
	Foreground  bool
	ReviewOnly  bool
	SavedReport string
	Correction  *Correction
}

func handoffOutcomeSchema() types.Property {
	return types.Property{Type: "string", Enum: []string{"complete", "continue", "blocked", "decision"}, Description: "complete if done, continue for more work, blocked for missing tools or prerequisites, decision for a coordinator choice."}
}

// The same role contract governs the model tool, incoming keys and repairs.
func (cfg Options) properties() map[string]types.Property {
	props := map[string]types.Property{
		"outcome":     handoffOutcomeSchema(),
		"summary":     {Type: "string", Description: "Answer or artifact path, key facts, risks and verification gaps."},
		"unfinished":  handoffList("Omit if complete. Otherwise list remaining tasks."),
		"next_action": {Type: "string", Description: fmt.Sprintf("Required for blocked or decision. Max %d bytes.", protocol.MaxNextActionBytes)},
	}
	if cfg.Foreground || !cfg.ReviewOnly {
		props["files"] = handoffList("Changed or delivered paths.")
		props["verification_checks"] = verificationChecksSchema()
	}
	if cfg.Foreground {
		props["evidence_ids"] = handoffList(fmt.Sprintf("Up to %d evidence IDs from this attempt.", MaxEvidenceIDs))
		props["evidence"] = handoffList("Exact quotes when requested.")
	}
	return props
}

func handoffList(description string) types.Property {
	return types.Property{Type: "array", Description: description, Items: &types.Property{Type: "string"}}
}

func Tool(cfg Options) types.ToolDef {
	description := "Call alone to finish. Include the answer in summary or alongside this call."
	props := cfg.properties()
	required := []string{"outcome"}
	if repair := cfg.Correction; repair != nil {
		description = "Correct only the rejected fields of the saved report."
		props, required = repair.fields.schema(props)
	} else {
		if cfg.SavedReport != "" {
			description = "Call alone to finish. Omit summary to reuse the previous standalone response."
		} else if cfg.Foreground {
			description = "Call alone to finish. Include applicable files and checks."
			required = append(required, "summary")
		}
	}
	return types.ToolDef{Type: "function", Function: types.FunctionDef{
		Name: protocol.SubmitResultTool, Description: description,
		Parameters: types.Parameters{Type: "object", Properties: props, Required: required},
	}}
}

func (fields fieldErrors) schema(all map[string]types.Property) (map[string]types.Property, []string) {
	props := make(map[string]types.Property, len(fields))
	required := make([]string, 0, len(fields))
	for _, f := range fields {
		prop := all[f.name]
		if f.check >= 0 {
			row := all["verification_checks"].Items
			if row == nil {
				continue
			}
			prop = *row
			if f.name != "" {
				prop = row.Properties[f.name]
			}
		}
		if prop.Type == "" {
			continue
		}
		prop.Description = ""
		key := f.path()
		props[key] = prop
		required = append(required, key)
	}
	return props, required
}
