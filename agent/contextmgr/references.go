package contextmgr

import (
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"

	"nekocode/agent/contextmgr/token"
	"nekocode/protocol"
	"nekocode/provider/types"
)

// Persistent record pointers share the compaction reserve. Volatile task
// references occupy a separate request tail measured after JSON escaping.
const MaxTaskReferences = 16
const taskReferencesBytes = 4096

func recordReferenceBudget(remaining int) int { return min(512, remaining/4) }

func historicalDataMessage(kind, content string) types.Message {
	if content == "" {
		return types.Message{}
	}
	return contextDataMessage(map[string]string{"kind": kind, "content": content})
}

// Wrap typed reference data in a single quoted, non-instruction envelope.
func contextDataMessage(content any) types.Message {
	data, err := json.Marshal(map[string]any{"context_data": content})
	if err != nil {
		return types.Message{}
	}
	return types.Message{Role: "user", Source: types.MessageSourceContextData, Content: string(data)}
}

func recordListing(a protocol.ToolOutputArtifact) string {
	if a.RecordLabel == "" {
		return a.Path
	}
	return fmt.Sprintf("%q: %s", a.RecordLabel, a.Path)
}

func recordReference(artifact protocol.ToolOutputArtifact) types.Message {
	text := recordListing(artifact)
	msg := historicalDataMessage("saved_record", text)
	msg.ToolOutput = artifact
	return msg
}

// Retain the structured receipt for later compactions even when this
// summary already lists the label and its file together.
func archiveListsRecord(archive string, artifact protocol.ToolOutputArtifact) bool {
	quoted := recordListing(artifact)
	plain := artifact.Path
	if artifact.RecordLabel != "" {
		plain = artifact.RecordLabel + ": " + artifact.Path
	}
	// Match complete listings so batch-10 cannot hide batch-1.
	for line := range strings.SplitSeq(archive, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if line == quoted || line == plain {
			return true
		}
	}
	return false
}

// Carry forward at most four archived records in save order. Rebuild from
// structured receipts, never from paths mentioned by the model in its summary.
func renderRecordReferences(records iter.Seq[protocol.ToolOutputArtifact], remaining int) []types.Message {
	budget := recordReferenceBudget(remaining)
	if budget <= 8 {
		return nil
	}
	var refs []types.Message
	for a := range records {
		ref := recordReference(a)
		cost := token.EstimateTokens([]types.Message{ref}) + 8
		if cost > budget {
			continue
		}
		budget -= cost
		refs = append(refs, ref)
		if budget <= 8 || len(refs) == protocol.MaxRecordReferences {
			break
		}
	}
	slices.Reverse(refs)
	return refs
}
