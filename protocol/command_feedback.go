package protocol

import (
	"context"
	"strings"
	"unicode"
)

type commandStatusDisplayKey struct{}

// WithCommandStatusDisplay marks a client that displays setting changes in its status UI.
func WithCommandStatusDisplay(ctx context.Context) context.Context {
	return context.WithValue(ctx, commandStatusDisplayKey{}, true)
}

func HasCommandStatusDisplay(ctx context.Context) bool {
	displayed, _ := ctx.Value(commandStatusDisplayKey{}).(bool)
	return displayed
}

// IsSlashCommandInput reports whether the first token could be a slash command.
// A single-component path such as /tmp still requires a registry lookup.
func IsSlashCommandInput(input string) bool {
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "/") {
		return false
	}
	if i := strings.IndexFunc(input, unicode.IsSpace); i >= 0 {
		input = input[:i]
	}
	return !strings.Contains(input[1:], "/")
}
