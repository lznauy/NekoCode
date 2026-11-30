// Package commands owns runtime slash command registration, execution and discovery.
package commands

import (
	"context"
	"strings"
	"sync"
)

type Handler func(ctx context.Context, args []string) (string, error)

type command struct {
	description string
	handle      Handler
}

type Registry struct {
	mu      sync.RWMutex
	entries map[string]command
}

func (r *Registry) Available() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries) != 0
}

// Register adds a runtime-owned slash command.
func (r *Registry) Register(name, description string, handler Handler) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || handler == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[string]command)
	}
	r.entries[name] = command{description: strings.TrimSpace(description), handle: handler}
}

func (r *Registry) Execute(ctx context.Context, input string) (string, bool, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) == 0 {
		return "", false, nil
	}
	head := strings.ToLower(fields[0])
	if !strings.HasPrefix(head, "/") {
		return "", false, nil
	}
	r.mu.RLock()
	command, ok := r.entries[strings.TrimPrefix(head, "/")]
	r.mu.RUnlock()
	if !ok {
		return "", false, nil
	}
	response, err := command.handle(ctx, fields[1:])
	return response, true, err
}
