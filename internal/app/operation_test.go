package app

import (
	"context"
	"testing"
)

func TestBotRejectsOverlappingOperationsBeforeBindingHost(t *testing.T) {
	b := &Bot{}
	if err := b.operations.acquire(t.Context(), foregroundOperation); err != nil {
		t.Fatal(err)
	}
	host := &subagentDemoHost{}
	b.operations.bindHost(t.Context(), host)
	if _, err := b.Run(context.Background(), "", nil, nil); err == nil {
		t.Fatal("concurrent Run accepted")
	}
	if _, err := b.ExecuteCommand(context.Background(), "", nil); err == nil {
		t.Fatal("concurrent command accepted")
	}
	if b.operations.currentHost() != host {
		t.Fatal("rejected operation replaced the active host")
	}
	b.operations.release()
	if b.operations.currentHost() != nil || b.operations.confirmSource() != nil {
		t.Fatal("released operation retained callbacks")
	}
}

func TestCommandUnbindsCallbackHost(t *testing.T) {
	b := newPersistTestBot(t)
	host := &subagentDemoHost{}
	if _, err := b.ExecuteCommand(t.Context(), "ordinary input", host); err != nil {
		t.Fatal(err)
	}
	if b.operations.currentHost() != nil || b.operations.confirmSource() != nil {
		t.Fatal("command retained its callback host")
	}
}
