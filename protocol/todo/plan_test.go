package todo

import (
	"strings"
	"testing"
)

func TestPatchReportsAllMissingEvidenceAndRespectsOptionalResult(t *testing.T) {
	plan := []Item{
		{ID: "t1", Step: 1, Content: "step one", Status: "pending"},
		{ID: "t2", Step: 2, Content: "step two", Status: "pending"},
		{ID: "t3", Step: 3, Content: "step three", Status: "pending"},
		{ID: "t4", Step: 4, Content: "step four", Status: "pending"},
	}
	updates := []Item{
		{Step: 1, Status: "completed"},
		{Step: 2, Status: "completed"},
		{Step: 3, Status: "blocked"},
	}
	_, err := PatchWithOptions(plan, updates, true)
	if err == nil {
		t.Fatal("expected error when requireResult=true")
	}
	msg := err.Error()
	for _, want := range []string{"completed steps 1, 2 require a brief result", "step 3 (blocked) requires a reason", "no changes applied"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q missing %q", msg, want)
		}
	}

	// Ordinary chats allow completing steps without a result note, while blocked still needs a reason.
	got, err := PatchWithOptions(plan, updates[:2], false)
	if err != nil {
		t.Fatalf("optional result rejected: %v", err)
	}
	if got[0].Status != "completed" || got[1].Status != "completed" {
		t.Fatalf("unexpected statuses: %+v", got)
	}
	if _, err := PatchWithOptions(plan, updates[2:3], false); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("blocked without reason should still fail: %v", err)
	}
}
