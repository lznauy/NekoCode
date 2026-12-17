package core

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"nekocode/protocol"
)

func CloneMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = CloneJSONValue(value)
	}
	return output
}

func CloneJSONValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return CloneMap(value)
	case []any:
		output := make([]any, len(value))
		for i := range value {
			output[i] = CloneJSONValue(value[i])
		}
		return output
	case map[string]string:
		return maps.Clone(value)
	case json.RawMessage:
		return slices.Clone(value)
	case []byte:
		return slices.Clone(value)
	case []string:
		return append([]string(nil), value...)
	default:
		return value
	}
}

func CloneQuestions(input []protocol.QuestionItem) []protocol.QuestionItem {
	output := append([]protocol.QuestionItem(nil), input...)
	for i := range output {
		output[i].Options = append([]protocol.QuestionOption(nil), input[i].Options...)
	}
	return output
}

func (v ApprovalView) Clone() ApprovalView {
	v.Args = CloneMap(v.Args)
	v.Metadata = CloneMap(v.Metadata)
	v.Approval = v.Approval.Clone()
	v.ResolvedAt = CloneTime(v.ResolvedAt)
	return v
}

func (v QuestionView) Clone() QuestionView {
	v.Questions = CloneQuestions(v.Questions)
	v.ResolvedAt = CloneTime(v.ResolvedAt)
	return v
}

func CloneTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

func CloneSnapshot(in RunSnapshot) RunSnapshot {
	out := in
	out.FinishedAt = CloneTime(in.FinishedAt)
	out.Tools = append([]ToolView(nil), in.Tools...)
	for i := range out.Tools {
		out.Tools[i].FinishedAt = CloneTime(in.Tools[i].FinishedAt)
	}
	out.Todos = append([]protocol.TodoItem(nil), in.Todos...)
	out.SubAgents = append([]SubAgentView(nil), in.SubAgents...)
	for i := range out.SubAgents {
		out.SubAgents[i].FinishedAt = CloneTime(in.SubAgents[i].FinishedAt)
		out.SubAgents[i].Skills = append([]string(nil), in.SubAgents[i].Skills...)
	}
	out.Approvals = make([]ApprovalView, len(in.Approvals))
	for i, approval := range in.Approvals {
		out.Approvals[i] = approval.Clone()
	}
	out.Questions = make([]QuestionView, len(in.Questions))
	for i, question := range in.Questions {
		out.Questions[i] = question.Clone()
	}
	return out
}
