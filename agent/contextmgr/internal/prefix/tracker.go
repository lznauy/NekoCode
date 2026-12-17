package prefix

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"nekocode/internal/calllog"
)

type Miss struct {
	Tokens int
	Parts  []string
}

// CallStats describes one model request's cache outcome. The JSON tags
// pin the shape used by session.json: renaming a Go field must not silently
// invalidate previously saved sessions.
type CallStats struct {
	Request    int      `json:"request"`
	HitTokens  int      `json:"hit_tokens"`
	MissTokens int      `json:"miss_tokens"`
	Parts      []string `json:"parts,omitempty"`
}

// TurnStats summarizes cache behavior across one user conversation.
// A conversation may contain multiple model requests while tools are running.
type TurnStats struct {
	Requests   int       `json:"requests"`
	HitTokens  int       `json:"hit_tokens"`
	MissTokens int       `json:"miss_tokens"`
	PeakMiss   CallStats `json:"peak_miss"`
	LowestHit  CallStats `json:"lowest_hit"`
}

type Tracker struct {
	compacted bool
	previous  *Shape
	pending   []string
	calls     []CallStats
	turn      TurnStats
}

// Baseline carries the last observed request's cache-relevant head
// across a process boundary. Only the static system/tools head is retained;
// historical data and messages remain in the session rather than being copied
// into this diagnostic. A restored tracker can identify a changed head without
// calling an unchanged resumed request a cold start.
type Baseline struct {
	System string // full hex digest of static system instructions (Layer 0)
	Tools  string // full hex digest of the tool definitions
}

// Baseline reports the head digests of the last observed request.
func (t *Tracker) Baseline() Baseline {
	if t.previous == nil {
		return Baseline{}
	}
	return Baseline{
		System: hex.EncodeToString(t.previous.system[:]),
		Tools:  hex.EncodeToString(t.previous.tools[:]),
	}
}

// RestoreBaseline seeds previous from a persisted baseline. History stays
// empty on purpose: it is append-only within an epoch, so the append-only
// check passes and the first miss after a resume is attributed to
// system/tools (we changed the head) rather than to cold-start.
func (t *Tracker) RestoreBaseline(baseline Baseline) {
	system, sysOK := decodePrefixDigest(baseline.System)
	tools, toolsOK := decodePrefixDigest(baseline.Tools)
	if !sysOK || !toolsOK {
		return
	}
	t.previous = &Shape{system: system, tools: tools}
}

func decodePrefixDigest(value string) ([32]byte, bool) {
	var digest [32]byte
	if value == "" {
		return digest, false
	}
	raw, err := hex.DecodeString(value)
	if err != nil || len(raw) != len(digest) {
		return digest, false
	}
	copy(digest[:], raw)
	return digest, true
}

func (t *Tracker) Observe(current Shape) {
	t.turn.Requests++
	if t.previous == nil {
		t.pending = []string{"cold-start"}
	} else {
		t.pending = changedPrefixParts(*t.previous, current)
	}
	// Compaction is a cause of a history rewrite, not a separate prefix
	// segment. Consume it only on an observed request, not preflight drafts.
	if t.compacted {
		if slices.Contains(t.pending, "history") {
			t.pending = append(t.pending, "compaction")
		}
		t.compacted = false
	}
	t.previous = &current
	parts := t.missParts()
	t.calls = append(t.calls, CallStats{Request: t.turn.Requests, Parts: parts})
}

func (t *Tracker) MarkCompacted() { t.compacted = true }

func (t *Tracker) missParts() []string {
	if len(t.pending) == 0 {
		return []string{"tail/provider"}
	}
	return slices.Clone(t.pending)
}

func (t *Tracker) RecordCache(hit, miss int) Miss {
	if hit > 0 {
		t.turn.HitTokens += hit
	}
	if miss <= 0 {
		t.recordCall(hit, 0)
		return Miss{}
	}
	t.turn.MissTokens += miss
	parts := t.missParts()
	event := Miss{Tokens: miss, Parts: parts}
	t.recordCall(hit, miss)
	return event
}

func (t *Tracker) recordCall(hit, miss int) {
	if len(t.calls) == 0 {
		return
	}
	call := &t.calls[len(t.calls)-1]
	call.HitTokens += hit
	call.MissTokens += miss
	t.turn.PeakMiss = CallStats{}
	t.turn.LowestHit = CallStats{}
	for _, candidate := range t.calls {
		if candidate.MissTokens > t.turn.PeakMiss.MissTokens {
			t.turn.PeakMiss = clonePrefixCall(candidate)
		}
		if candidate.HitTokens+candidate.MissTokens == 0 {
			continue
		}
		if t.turn.LowestHit.Request == 0 || lowerHitRatio(candidate, t.turn.LowestHit) {
			t.turn.LowestHit = clonePrefixCall(candidate)
		}
	}
}

func lowerHitRatio(a, b CallStats) bool {
	aTotal := a.HitTokens + a.MissTokens
	bTotal := b.HitTokens + b.MissTokens
	return int64(a.HitTokens)*int64(bTotal) < int64(b.HitTokens)*int64(aTotal)
}

func clonePrefixCall(call CallStats) CallStats {
	call.Parts = slices.Clone(call.Parts)
	return call
}

func (stats TurnStats) Clone() TurnStats {
	stats.PeakMiss = clonePrefixCall(stats.PeakMiss)
	stats.LowestHit = clonePrefixCall(stats.LowestHit)
	return stats
}

// IsZero reports whether the turn has anything /context can display. Hit and
// miss tokens always accompany an accounted request (Tracker.Observe runs
// before RecordCache), so these three fields fully decide it.
func (s TurnStats) IsZero() bool {
	return s.Requests == 0 && s.PeakMiss.MissTokens == 0 && s.LowestHit.Request == 0
}

func (t *Tracker) TurnStats() TurnStats {
	return t.turn.Clone()
}

// Diagnostics returns the pending change classification plus the fingerprint
// of the most recently observed request shape, for the per-call evidence
// log. After Observe, previous holds the current request — so these hashes
// identify this call's prefix, comparable across records. The same
// tail/provider fallback as RecordCache applies: an empty parts list means
// "append-only, provider-side miss", which must be visible in the log rather
// than omitted as if diagnostics were missing.
func (t *Tracker) Diagnostics() calllog.PrefixDiag {
	if t.previous == nil {
		return calllog.PrefixDiag{}
	}
	diag := calllog.PrefixDiag{ChangedParts: t.missParts()}
	diag.SystemHash = calllog.ShortDigest(t.previous.system)
	diag.ToolsHash = calllog.ShortDigest(t.previous.tools)
	if t.previous.skillsKnown {
		diag.SkillsHash = "v1:" + hex.EncodeToString(t.previous.skills[:])
		diag.SkillMessages = t.previous.skillMessages
	}
	diag.HistoryCount = len(t.previous.history)
	var joined []byte
	for _, h := range t.previous.history {
		joined = append(joined, h[:]...)
	}
	diag.HistoryHash = calllog.ShortDigest(sha256.Sum256(joined))
	return diag
}

// BeginTurn starts cache accounting for a new user conversation while keeping
// the previous request shape as the comparison baseline.
func (t *Tracker) BeginTurn() {
	t.pending = nil
	t.calls = nil
	t.turn = TurnStats{}
}

func (t *Tracker) Reset() {
	*t = Tracker{}
}
