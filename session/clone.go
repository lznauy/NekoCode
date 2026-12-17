package session

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"

	"nekocode/agent/policy/ledger"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func (g *Goal) clone() *Goal {
	if g == nil {
		return nil
	}
	out := *g
	out.PreservedFiles = slices.Clone(g.PreservedFiles)
	out.RecentObservations = slices.Clone(g.RecentObservations)
	return &out
}

// Clone separates all mutable session data, including the transcript omitted
// from session.json. JSON round-tripping the entire snapshot would lose it.
func (s *Snapshot) Clone() *Snapshot {
	if s == nil {
		return nil
	}
	out := s.cloneMetadata()
	out.Todos = append([]protocol.TodoItem(nil), s.Todos...)
	out.SequentialPlans = maps.Clone(s.SequentialPlans)
	out.TodoPlans = s.TodoPlans.Clone()
	out.RoleTodos = s.RoleTodos.Clone()
	out.Messages = types.CloneMessages(s.Messages)
	out.Transcript = types.CloneMessages(s.Transcript)
	out.LoadedSkills = slices.Clone(s.LoadedSkills)
	if s.PrefixTurn != nil {
		stats := s.PrefixTurn.Clone()
		out.PrefixTurn = &stats
	}
	return out
}

// The caller must either clone the context fields or replace them with a
// detached live context before publishing this copy.
func (s *Snapshot) cloneMetadata() *Snapshot {
	out := *s
	out.Goal = s.Goal.clone()
	if s.Subagent != nil {
		metadata := *s.Subagent
		metadata.Skills = slices.Clone(s.Subagent.Skills)
		metadata.ResultInputs = slices.Clone(s.Subagent.ResultInputs)
		metadata.ToolCeiling = slices.Clone(s.Subagent.ToolCeiling)
		metadata.Attempts = slices.Clone(s.Subagent.Attempts)
		out.Subagent = &metadata
	}
	out.CheckpointTurns = slices.Clone(s.CheckpointTurns)
	out.Ledger.ReadFiles = slices.Clone(s.Ledger.ReadFiles)
	out.Ledger.ModifiedFiles = slices.Clone(s.Ledger.ModifiedFiles)
	out.Ledger.BlockedTools = cloneToolEvents(s.Ledger.BlockedTools)
	out.Ledger.ToolErrors = cloneToolEvents(s.Ledger.ToolErrors)
	return &out
}

func cloneToolEvents(events []ledger.ToolEvent) []ledger.ToolEvent {
	out := slices.Clone(events)
	for i := range out {
		if out[i].Args != nil {
			out[i].Args = cloneValue(out[i].Args).(map[string]any)
		}
	}
	return out
}

// Tool arguments are JSON values; preserve numeric types rather than encode
// and decode them merely to copy their maps and arrays.
func cloneValue(value any) any {
	if value == nil {
		return nil
	}
	switch value := value.(type) {
	case map[string]any:
		if value == nil {
			return map[string]any(nil)
		}
		out := make(map[string]any, len(value))
		for k, v := range value {
			out[k] = cloneValue(v)
		}
		return out
	case []any:
		out := slices.Clone(value)
		for i := range out {
			out[i] = cloneValue(out[i])
		}
		return out
	case []string:
		return slices.Clone(value)
	case json.RawMessage:
		return slices.Clone(value)
	case []byte:
		return slices.Clone(value)
	default:
		return cloneComposite(reflect.ValueOf(value)).Interface()
	}
}

// Args normally contains JSON-decoded map[string]any and []any values. Copy
// other exported slice/map shapes too, so programmatic callers cannot leave
// aliases inside an otherwise detached session snapshot.
func cloneComposite(value reflect.Value) reflect.Value {
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.New(value.Type()).Elem()
		out.Set(cloneComposite(value.Elem()))
		return out
	case reflect.Pointer:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.New(value.Type().Elem())
		out.Elem().Set(cloneComposite(value.Elem()))
		return out
	case reflect.Map:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.MakeMapWithSize(value.Type(), value.Len())
		iter := value.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), cloneComposite(iter.Value()))
		}
		return out
	case reflect.Slice:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := 0; i < value.Len(); i++ {
			out.Index(i).Set(cloneComposite(value.Index(i)))
		}
		return out
	case reflect.Array:
		out := reflect.New(value.Type()).Elem()
		for i := 0; i < value.Len(); i++ {
			out.Index(i).Set(cloneComposite(value.Index(i)))
		}
		return out
	case reflect.Struct:
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		for i := 0; i < value.NumField(); i++ {
			if out.Field(i).CanSet() && value.Field(i).CanInterface() {
				out.Field(i).Set(cloneComposite(value.Field(i)))
			}
		}
		return out
	default:
		return value
	}
}
