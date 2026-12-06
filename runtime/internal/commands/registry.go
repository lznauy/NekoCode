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

func (r *Registry) Contains(input string) bool {
	if !strings.HasPrefix(strings.TrimSpace(input), "/") {
		return false
	}
	_, ok := r.lookup(commandFields(input))
	return ok
}

func (r *Registry) lookup(fields []string) (command, bool) {
	if len(fields) == 0 {
		return command{}, false
	}
	head := strings.ToLower(fields[0])
	if !strings.HasPrefix(head, "/") {
		return command{}, false
	}
	r.mu.RLock()
	command, ok := r.entries[strings.TrimPrefix(head, "/")]
	r.mu.RUnlock()
	return command, ok
}

func (r *Registry) Execute(ctx context.Context, input string) (string, bool, error) {
	fields := commandFields(input)
	command, ok := r.lookup(fields)
	if !ok {
		return "", false, nil
	}
	response, err := command.handle(ctx, fields[1:])
	return response, true, err
}

// Older text clients may still submit the original IM verbs.
func commandFields(input string) []string {
	fields := strings.Fields(input)
	if len(fields) > 0 {
		switch strings.ToLower(fields[0]) {
		case "/connect", "/disconnect":
			fields[0] = fields[0][1:]
			return append([]string{"/im"}, fields...)
		}
	}
	return fields
}
