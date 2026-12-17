package subagent

import (
	"context"
	"fmt"
	"slices"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/refbridge"
)

// The task scope survives attempts, but cannot alias the parent or a sibling.
func referenceScope(cfg RunConfig) string {
	return cfg.SessionID + "/subagents/" + cfg.SubagentID
}

func (cfg RunConfig) hasReferenceScope(store *core.OutputStore) bool {
	return store != nil && cfg.SessionID != "" && cfg.SubagentID != "" && cfg.AttemptID != ""
}

func referenceReader(cfg RunConfig, mgr *ctxmgr.Manager, store *core.OutputStore) refbridge.Reader {
	if !cfg.hasReferenceScope(store) || (!slices.Contains(cfg.Profile.Tools, "context_refs") && !slices.Contains(cfg.Profile.Tools, "evidence")) {
		return nil
	}
	return func(ctx context.Context, q refbridge.Query) (refbridge.Page, error) {
		if q.TaskID != "" || q.AttemptID != "" {
			return refbridge.Page{}, fmt.Errorf("child cannot select another evidence scope")
		}
		tool := "context_refs"
		if q.Kind == refbridge.EvidenceKind {
			tool = "evidence"
		} else if q.Kind != "" && q.Kind != refbridge.ReadPreviewKind {
			return refbridge.Page{}, fmt.Errorf("invalid reference kind")
		}
		if !slices.Contains(cfg.Profile.Tools, tool) {
			return refbridge.Page{}, fmt.Errorf("reference tool unavailable")
		}
		identity := protocol.ExecutionFromContext(ctx)
		if identity.TaskID != cfg.SubagentID || identity.AttemptID != cfg.AttemptID || core.OutputStoreFromContext(ctx) != store {
			return refbridge.Page{}, fmt.Errorf("reference actor unavailable")
		}
		if q.Kind == refbridge.ReadPreviewKind {
			if cfg.visibleReads == nil || !cfg.ReviewOnly || !slices.Contains(cfg.Profile.Tools, "read") || len(q.Search) == 0 || len(q.Search) > 128 {
				return refbridge.Page{}, fmt.Errorf("read preview search unavailable")
			}
			return refbridge.Page{Excerpt: cfg.visibleReads.find(q.Search)}, ctx.Err()
		}
		base, tail, lazy := mgr.TranscriptTail()
		if !lazy {
			base = 0
		}
		return cfg.References.Read(ctx, referenceScope(cfg), q, base, tail)
	}
}
