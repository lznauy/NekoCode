package slash

import (
	"strings"
	"unicode"

	"nekocode/protocol"
)

const RevisionFlag = "--if-match="

// Split returns a lower-case slash command (including the slash) and the
// original argument text. Absolute paths with multiple components are text.
func Split(input string) (string, string) {
	if !protocol.IsSlashCommandInput(input) {
		return "", ""
	}
	name, tail := CutWord(input)
	return strings.ToLower(name), tail
}

// CutWord splits one command word without normalizing spaces in the remaining text.
func CutWord(s string) (string, string) {
	s = strings.TrimSpace(s)
	if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
		return s[:i], strings.TrimSpace(s[i:])
	}
	return s, ""
}

type MCPAction struct {
	Verb, Server, Revision string
	EmptyRevision          bool
}

// ParseMCP preserves the exact server key used by the menu and OAuth notices.
// A missing revision is valid for text input. An explicit empty one must fail.
func ParseMCP(args string) MCPAction {
	verb, server := CutWord(args)
	revision, tagged := strings.CutPrefix(verb, RevisionFlag)
	if !tagged {
		return MCPAction{Verb: verb, Server: server}
	}
	verb, server = CutWord(server)
	return MCPAction{Verb: verb, Server: server, Revision: revision, EmptyRevision: revision == ""}
}

func (a MCPAction) Toggle() bool { return a.Verb == "enable" || a.Verb == "disable" }
