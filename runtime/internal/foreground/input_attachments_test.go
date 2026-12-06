package foreground

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestRuntimeRejectsAttachmentsWithoutImageToolCapability(t *testing.T) {
	rt := New(&testBot{}, api.ServiceGroups{})
	_, err := rt.StartRun(context.Background(), core.Input{
		Text:   "inspect [Image #1]",
		Images: []core.ImageAttachment{{Label: "[Image #1]", Path: "/tmp/paste.png"}},
	})
	if err == nil || !strings.Contains(err.Error(), "image attachments require") {
		t.Fatalf("StartRun error = %v", err)
	}
}

func TestStartRunSerializesImageCapabilityWithRuntimeMutation(t *testing.T) {
	capabilityEntered := make(chan struct{})
	releaseCapability := make(chan struct{})
	releaseRun := make(chan struct{})
	var applyCalled atomic.Bool
	bot := &testBot{run: func(string, api.RunHost) (string, error) {
		<-releaseRun
		return "", nil
	}}
	services := testBotServices(bot)
	services.Models.ImageAttachmentsEnabled = func() bool {
		close(capabilityEntered)
		<-releaseCapability
		return true
	}
	services.Models.SetReasoningEffort = func(string) error {
		applyCalled.Store(true)
		return nil
	}
	rt := New(bot, services)
	defer func() {
		close(releaseRun)
		_ = rt.Close()
	}()
	startDone := make(chan error, 1)
	go func() {
		_, err := rt.StartRun(context.Background(), core.Input{
			Text:   "inspect [Image #1]",
			Images: []core.ImageAttachment{{Label: "[Image #1]", Path: "/tmp/paste.png"}},
		})
		startDone <- err
	}()
	<-capabilityEntered
	applyDone := make(chan error, 1)
	applyAttempted := make(chan struct{})
	go func() {
		close(applyAttempted)
		err := rt.SetReasoningEffort("high")
		applyDone <- err
	}()
	<-applyAttempted
	mutationCrossed := false
	var applyErr error
	select {
	case applyErr = <-applyDone:
		mutationCrossed = true
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseCapability)
	if mutationCrossed {
		t.Fatal("config mutation crossed the in-flight image capability check")
	}
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}
	if !mutationCrossed {
		applyErr = <-applyDone
	}
	if applyErr == nil || !strings.Contains(applyErr.Error(), "run") {
		t.Fatalf("ApplyConfig error = %v, want active-run rejection", applyErr)
	}
	if applyCalled.Load() {
		t.Fatal("config service ran after image capability was accepted")
	}
}
