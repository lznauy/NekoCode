package protocol

// SessionDefaultModel and SessionDefaultEffort instruct SelectSessionModel to
// clear the session-scoped override and restore the configured default from
// config.json (or the active role's pinned model when applicable).
const (
	SessionDefaultModel  = "\x00default"
	SessionDefaultEffort = "default"
)
