package toolpolicy

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/google/uuid"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

type writeDraft struct {
	id, path, content string
}

// WriteDrafts belongs to a single actor's run. The serial governance pass
// prepares calls before concurrent execution, previews and permission checks.
type WriteDrafts struct {
	recent []writeDraft
}

func (d *WriteDrafts) Check(ctx context.Context, gov *policy.Policy, manager *workspace.Manager, call *core.ToolCallItem) policy.Outcome {
	if call.Name != "write" || call.EffectiveName != "" {
		return Check(ctx, gov, manager, *call)
	}
	path, _ := call.Args["path"].(string)
	rawRef, hasReuse := call.Args["reuse"]
	ref, refIsString := rawRef.(string)
	if hasReuse && (rawRef == nil || (refIsString && strings.TrimSpace(ref) == "")) {
		args := maps.Clone(call.Args)
		delete(args, "reuse")
		call.Args = args
		hasReuse = false
	}
	if hasReuse {
		if rawContent, hasContent := call.Args["content"]; hasContent && rawContent != nil {
			return policy.Outcome{Decision: policy.Decision{Action: policy.Reject, Reason: "Supply either content (omit reuse) or reuse (omit content), not both."}}
		}
		ref = strings.TrimSpace(ref)
		var found bool
		for _, draft := range d.recent {
			if draft.id == ref && draft.path == path {
				args := maps.Clone(call.Args)
				delete(args, "reuse")
				args["content"] = draft.content
				args["_existing_draft"] = true
				call.Args = args
				found = true
				break
			}
		}
		if !found {
			return policy.Outcome{Decision: policy.Decision{Action: policy.Reject, Reason: "Unknown write draft for this run and path; supply full content."}}
		}
	}
	decision := Check(ctx, gov, manager, *call)
	content, ok := call.Args["content"].(string)
	if decision.Action != policy.Reject || decision.ReasonCode != builtin.ReadBeforeWrite || !ok || len(content) > 256<<10 {
		return decision
	}
	if !hasReuse {
		ref = uuid.NewString()
		if len(d.recent) == 4 {
			d.recent = d.recent[1:]
		}
		d.recent = append(d.recent, writeDraft{id: ref, path: path, content: content})
	}
	decision.Reason += fmt.Sprintf(" 草稿已保留。读取后若原提案仍适用，用相同 path 和 reuse=%q（省略 content）重新调用 write；需调整则传新 content（省略 reuse）。", ref)
	return decision
}
