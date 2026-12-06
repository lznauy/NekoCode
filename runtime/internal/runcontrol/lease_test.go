package runcontrol

import "testing"

func TestCancelledInteractionSkipsAdmissionAndQueue(t *testing.T) {
	done := make(chan struct{})
	close(done)
	lease := NewLease()
	publish := func(uint64, bool, func()) { t.Error("cancelled prompt published a queue transition") }
	if release, ok := lease.AcquireInteraction(done, publish); ok {
		release()
		t.Error("cancelled prompt acquired free slot")
	}
	release, ok := lease.AcquireInteraction(nil, nil)
	if !ok {
		t.Fatal("live prompt failed to acquire slot")
	}
	defer release()
	if _, ok := lease.AcquireInteraction(done, publish); ok {
		t.Error("cancelled prompt acquired occupied slot")
	}
}

func TestInteractionCancelledAsSlotBecomesFree(t *testing.T) {
	lease := NewLease()
	current, _ := lease.AcquireInteraction(nil, nil)
	done := make(chan struct{})
	var transitions []bool
	publish := func(_ uint64, waiting bool, commit func()) {
		transitions = append(transitions, waiting)
		if waiting {
			close(done)
			current()
		}
		if commit != nil {
			commit()
		}
	}
	if release, ok := lease.AcquireInteraction(done, publish); ok {
		release()
		t.Fatal("queued prompt acquired slot after cancellation")
	}
	if len(transitions) != 2 || !transitions[0] || transitions[1] {
		t.Fatalf("unexpected queue transitions: %v", transitions)
	}
	if len(lease.interaction) != 0 {
		t.Fatal("cancelled prompt retained slot")
	}
}
