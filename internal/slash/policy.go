// Package slash describes built-in slash commands shared by the application,
// runtime and client. Only the host registry decides if a command exists.
package slash

import "strings"

// Access describes the foreground resources a handler needs. Unclassified
// handlers take the writer and save any changes to conversation history.
type Access uint8

const (
	SaveHistory Access = iota
	WriterOnly         // Configuration or a handler which commits its own snapshot.
	NoWriter           // Runs without claiming the current session writer.
	Local              // No run lifecycle.
)

type Background uint8

const (
	RequireIdle Background = iota
	Allow
	CheckGoal
)

type Policy struct {
	Access     Access
	Background Background
}

// PolicyFor accepts the result of Split. Only the command name is folded.
// The subcommands of worktree and a2a require exact spelling.
func PolicyFor(name, args string) Policy {
	switch name {
	case "/help", "/tasks":
		// Built-in help is registered as local. Custom non-local handlers
		// still use normal history persistence.
		return Policy{SaveHistory, Allow}
	case "/new", "/sessions":
		return Policy{NoWriter, Allow}
	case "/export":
		return Policy{NoWriter, RequireIdle}
	case "/fork":
		return Policy{WriterOnly, RequireIdle}
	case "/rewind":
		return Policy{WriterOnly, Allow}
	case "/mode", "/model", "/effort":
		if args == "" {
			return Policy{NoWriter, Allow}
		}
		return Policy{WriterOnly, Allow}
	case "/goal":
		if args == "" {
			return Policy{Local, Allow}
		}
		return Policy{WriterOnly, CheckGoal}
	case "/plan", "/workspace":
		if args == "" {
			return Policy{NoWriter, RequireIdle}
		}
		return Policy{WriterOnly, RequireIdle}
	case "/index":
		if args == "" || strings.EqualFold(args, "status") {
			return Policy{NoWriter, RequireIdle}
		}
		return Policy{WriterOnly, RequireIdle}
	case "/worktree":
		action, target := CutWord(args)
		switch action {
		case "", "list":
			return Policy{NoWriter, Allow}
		case "diff", "verify":
			return Policy{Local, Allow}
		case "apply":
			// The handler saves its checkpoint only if it opens one.
			if id, extra := CutWord(target); id != "" && extra == "" {
				return Policy{WriterOnly, Allow}
			}
		}
		return Policy{WriterOnly, RequireIdle}
	case "/a2a":
		action, _ := CutWord(args)
		switch action {
		case "enable", "disable":
			return Policy{Local, RequireIdle}
		case "", "setup", "tasks":
			return Policy{NoWriter, RequireIdle}
		}
		return Policy{WriterOnly, RequireIdle}
	}
	return Policy{}
}
