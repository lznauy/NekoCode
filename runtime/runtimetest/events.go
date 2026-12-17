// Package runtimetest supplies real event streams for adapter tests.
package runtimetest

import (
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/history"
	"nekocode/runtime/internal/runstore"
)

type EventBus = eventbus.EventBus
type RunHistory = history.Archive

func NewEventBus() *EventBus { return eventbus.NewEventBus() }

func NewRecordedBus() (*EventBus, *RunHistory) {
	bus := NewEventBus()
	store := runstore.NewRunStore(0)
	bus.AddObserver(store.Record)
	return bus, history.New(store, bus)
}
