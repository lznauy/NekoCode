package state

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

func TestTaskViewDetachesReceipt(t *testing.T) {
	task := Task{
		ID: "worker", Status: "completed", Delivery: "delivered", DeliveryAttempts: 2,
		Issues: IssueHistory{Digest: "internal"}, BudgetBinding: "reservation",
		After: []string{"parent"}, PendingUpdates: []string{"first"},
		Prompt: strings.Repeat("z", 2048), Review: &protocol.TaskReview{},
	}
	task.Review.Files = []string{"file"}
	v := task.View()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"budget_binding", "issue_history", "reservation"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("exposed %s", key)
		}
	}
	if !strings.Contains(string(raw), `"notified":true`) || v.DeliveryAttempts != 2 || len(v.Prompt) >= len(task.Prompt) || task.LegacyNotified {
		t.Fatalf("bad view %s", raw)
	}
	v.After[0] = "other"
	v.PendingUpdates[0] = "other"
	v.Review.Files[0] = "other"
	if task.After[0] != "parent" || task.PendingUpdates[0] != "first" || task.Review.Files[0] != "file" {
		t.Fatal("view changed a live receipt")
	}
}

func TestDemandViewDoesNotTransferImageOwnership(t *testing.T) {
	d := Demand{Input: core.Input{Images: []protocol.ImageAttachment{{Path: "original", Release: func() {}, DiscardOnReject: true}}}}
	v := d.View()
	if v.Input.Images[0].Release != nil || v.Input.Images[0].DiscardOnReject {
		t.Fatal("view received ownership")
	}
	v.Input.Images[0].Path = "changed"
	if img := d.Input.Images[0]; img.Path != "original" || img.Release == nil || !img.DiscardOnReject {
		t.Fatal("view changed queued image")
	}
}

func TestViewSettlementMatchesReceipt(t *testing.T) {
	for _, status := range []string{"queued", "running", "waiting_approval", "completed", "partial", "failed", "interrupted"} {
		for _, delivery := range []string{"", "claimed", "failed", "delivered", "stopped", "future"} {
			for _, legacy := range []bool{false, true} {
				task := Task{Status: status, Delivery: delivery, LegacyNotified: legacy}
				v := task.View()
				a := task.Activity()
				if v.Unsettled() != a.Unsettled() ||
					v.DeliverySettled() != a.DeliverySettled() || v.InFlight() != a.InFlight() ||
					v.DeliveryStatus() != a.DeliveryStatus() || v.AwaitingNotification() != a.AwaitingNotification() ||
					v.WaitingForDelivery() != a.WaitingForDelivery() {
					t.Fatalf("view disagrees for %s/%s/%v", status, delivery, legacy)
				}
			}
		}
	}
	for _, status := range []string{"queued", "pending", "claimed", "done", "interrupted", "failed", "cancelled"} {
		d := Demand{Status: status}
		v := d.View()
		if v.InFlight() != d.Activity().InFlight() || v.Unsettled() != d.Activity().Unsettled() || v.Unstarted() != d.Activity().Unstarted() {
			t.Fatal(status)
		}
	}
}
