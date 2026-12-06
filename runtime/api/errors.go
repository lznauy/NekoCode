package api

import (
	"fmt"
)

// OpScopedSessionNavigation identifies a rejected change to the bound session.
const OpScopedSessionNavigation = "navigate_scoped_session"

type ErrorCode string

const (
	ErrorInvalidInput ErrorCode = "invalid_input"
	ErrorClosed       ErrorCode = "closed"
	ErrorBusy         ErrorCode = "busy"
	ErrorNotFound     ErrorCode = "not_found"
	ErrorConflict     ErrorCode = "conflict"
	ErrorUnsupported  ErrorCode = "unsupported"
)

// ProtocolError gives transports a stable code without coupling them to
// runtime's internal error strings.
type ProtocolError struct {
	Code      ErrorCode `json:"code"`
	Operation string    `json:"operation,omitempty"`
	Message   string    `json:"message"`
}

func (e *ProtocolError) Error() string {
	if e.Operation == "" {
		return "runtime: " + e.Message
	}
	return fmt.Sprintf("runtime: %s: %s", e.Operation, e.Message)
}

func NewError(code ErrorCode, operation, message string) *ProtocolError {
	return &ProtocolError{Code: code, Operation: operation, Message: message}
}
