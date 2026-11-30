package protocol

// SessionErrorCode classifies a failed restore for hosts that must preserve bindings.
type SessionErrorCode string

const (
	SessionNotFound     SessionErrorCode = "session_not_found"
	SessionIncompatible SessionErrorCode = "session_incompatible"
	SessionCorrupt      SessionErrorCode = "session_corrupt"
	SessionUnavailable  SessionErrorCode = "session_unavailable"
)

type SessionError struct {
	Code  SessionErrorCode
	Cause error
}

func (e *SessionError) Error() string { return e.Cause.Error() }
func (e *SessionError) Unwrap() error { return e.Cause }
