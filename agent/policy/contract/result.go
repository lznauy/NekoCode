package contract

import (
	"fmt"
	"maps"
)

func Control(r Result) (Decision, error) {
	d := Decision{Action: Continue}
	if r.Decision != nil {
		d = *r.Decision
	}
	switch d.Action {
	case Continue, Reject, Terminate:
	default:
		return d, fmt.Errorf("unknown decision action %q", d.Action)
	}
	if d.Action == Terminate && d.StopReason == "" {
		d.StopReason = StopPolicyBlocked
	}
	return d, nil
}

// Merge validates all controls and retains every hint and state update.
func Merge(results []Result) (Result, error) {
	out := Result{}
	var stop, rejection Decision
	for _, r := range results {
		if r.Err != nil {
			return Result{}, r.Err
		}
		d, err := Control(r)
		if err != nil {
			return Result{}, err
		}
		switch d.Action {
		case Terminate:
			mergeDecision(&stop, d)
		case Reject:
			mergeDecision(&rejection, d)
		}
		out.Hints = append(out.Hints, r.Hints...)
		if r.StatePatch != nil {
			if out.StatePatch == nil {
				out.StatePatch = &StatePatch{Ints: map[string]int64{}, Strings: map[string]string{}}
			}
			maps.Copy(out.StatePatch.Ints, r.StatePatch.Ints)
			maps.Copy(out.StatePatch.Strings, r.StatePatch.Strings)
		}
	}
	// A stopped rejection must remain a denial across nested hook merges.
	if stop.Action == Terminate {
		if rejection.Action == Reject {
			mergeDecision(&stop, rejection)
			stop.StopReason = StopPolicyBlocked
		}
		out.Decision = &stop
	} else if rejection.Action == Reject {
		out.Decision = &rejection
	}
	return out, nil
}

// Reason codes identify a single decision. Aggregates retain the messages.
func mergeDecision(dst *Decision, d Decision) {
	if dst.Action == "" {
		*dst = d
		return
	}
	dst.ReasonCode = ""
	if d.Reason != "" {
		if dst.Reason != "" {
			dst.Reason += "; "
		}
		dst.Reason += d.Reason
	}
	if d.Action == Terminate && terminalPriority(d.StopReason) > terminalPriority(dst.StopReason) {
		dst.StopReason = d.StopReason
	}
}

func terminalPriority(reason StopReason) int {
	switch reason {
	case StopPolicyBlocked:
		return 3
	case StopInterrupted:
		return 2
	case StopFormatError:
		return 1
	default:
		return 0
	}
}

func Validate(point string, r *Result) error {
	if r == nil {
		return nil
	}
	if r.Err != nil {
		return r.Err
	}
	d, err := Control(*r)
	if err != nil {
		return err
	}
	spec, _ := Point(point).Spec()
	if !spec.CanReject && d.Action == Reject {
		if Point(point) == PostToolUse || Point(point) == PostToolBatch {
			return fmt.Errorf("cannot reject a completed tool action")
		}
		return fmt.Errorf("%s is an observation event", point)
	}
	if !spec.CanStop && d.Action == Terminate {
		return fmt.Errorf("%s is an observation event", point)
	}
	return nil
}
