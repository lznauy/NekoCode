package contract

import (
	"testing"
)

// These permissions are compatibility boundaries, not a list generated from
// the registry: adding a point must choose its control behavior explicitly.
func TestPointControlCompatibility(t *testing.T) {
	guards := map[Point]bool{UserSubmit: true, PreModel: true, PreToolUse: true, Stop: true}
	post := map[Point]bool{PostToolUse: true, PostToolBatch: true}
	points := Points()
	if len(points) != 17 {
		t.Fatalf("unexpected canonical point count: %d", len(points))
	}
	names, ids := map[string]bool{}, map[Point]bool{}
	for _, spec := range points {
		if spec.Name == "" || spec.Description == "" || names[spec.Name] || ids[spec.Point] {
			t.Fatalf("invalid or duplicate event: %+v", spec)
		}
		names[spec.Name], ids[spec.Point] = true, true
		if !KnownPoint(spec.Point) {
			t.Fatalf("unrecognized point: %s", spec.Point)
		}
		for _, action := range []Action{Continue, Reject, Terminate} {
			err := Validate(string(spec.Point), &Result{Decision: &Decision{Action: action}})
			allowed := action == Continue || guards[spec.Point] || action == Terminate && post[spec.Point]
			if (err == nil) != allowed {
				t.Errorf("%s %s allowed=%v error=%v", spec.Point, action, allowed, err)
			}
		}

	}
	points[0].Name = "mutated"
	if Points()[0].Name == "mutated" {
		t.Fatal("caller can change registry")
	}
	if KnownPoint("unknown") {
		t.Fatal("unknown point accepted")
	}
}

func TestTerminalDenialSurvivesNestedMerges(t *testing.T) {
	deny := Result{Decision: &Decision{Action: Reject, Reason: "denied"}}
	complete := Result{Decision: &Decision{Action: Terminate, StopReason: StopCompleted}}
	for _, pair := range [][]Result{{deny, complete}, {complete, deny}} {
		merged, err := Merge(pair)
		if err != nil {
			t.Fatal(err)
		}
		for _, outer := range [][]Result{{merged, complete}, {complete, merged}} {
			final, err := Merge(outer)
			if err != nil {
				t.Fatal(err)
			}
			d, err := Control(final)
			if err != nil {
				t.Fatal(err)
			}
			if d.Action != Terminate || d.StopReason != StopPolicyBlocked {
				t.Fatalf("denial lost: %+v", d)
			}
		}
	}
}

func TestStateQuotaBoundaries(t *testing.T) {
	state := StatePatch{Strings: map[string]string{"x": string(make([]byte, MaxStateBytes-1))}}
	if err := ValidateState(state); err != nil {
		t.Fatal(err)
	}
	state.Strings["x"] += "x"
	if err := ValidateState(state); err == nil {
		t.Fatal("accepted state above byte limit")
	}
}

func FuzzMergeSafety(f *testing.F) {
	f.Add([]byte{1, 2, 0, 3})
	f.Add([]byte{2, 1, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 32 {
			return
		}
		var results []Result
		hasReject, hasStop := false, false
		for _, v := range data {
			r := Result{Hints: []Hint{{Content: "hint"}}}
			switch v % 4 {
			case 1:
				r.Decision = &Decision{Action: Reject, Reason: "denied"}
				hasReject = true
			case 2:
				r.Decision = &Decision{Action: Terminate, StopReason: StopCompleted}
				hasStop = true
			case 3:
				r.Decision = &Decision{Action: Terminate, StopReason: StopPolicyBlocked}
				hasStop = true
			}
			results = append(results, r)
		}
		merged, err := Merge(results)
		if err != nil {
			t.Fatal(err)
		}
		d, err := Control(merged)
		if err != nil {
			t.Fatal(err)
		}
		if hasReject && hasStop && (d.Action != Terminate || d.StopReason != StopPolicyBlocked) {
			t.Fatalf("denial lost: %+v", d)
		}
		if len(merged.Hints) != len(results) {
			t.Fatal("hints lost")
		}
		var nested Result
		for _, r := range results {
			nested, err = Merge([]Result{nested, r})
			if err != nil {
				t.Fatal(err)
			}
		}
		nd, err := Control(nested)
		if err != nil {
			t.Fatal(err)
		}
		if nd.Action != d.Action || nd.StopReason != d.StopReason {
			t.Fatalf("nested merge changes safety: %+v != %+v", nd, d)
		}
	})
}

func TestMixedStopAndRejectionCannotKeepSingleReasonCode(t *testing.T) {
	stop := Result{Decision: &Decision{Action: Terminate, StopReason: StopCompleted, ReasonCode: "finished", Reason: "done"}}
	deny := Result{Decision: &Decision{Action: Reject, ReasonCode: "restricted", Reason: "denied"}}
	for _, pair := range [][]Result{{stop, deny}, {deny, stop}} {
		m, err := Merge(pair)
		if err != nil || m.Decision == nil || m.Decision.StopReason != StopPolicyBlocked || m.Decision.ReasonCode != "" || m.Decision.Reason != "done; denied" {
			t.Fatalf("merged=%+v err=%v", m.Decision, err)
		}
	}
}
