package foreground

import (
	"fmt"

	"nekocode/runtime/api"
)

func (r *Runtime) SessionMessagesPage(offset, limit int) (api.SessionMessagePage, error) {
	if offset < 0 || limit < 1 || limit > 1000 {
		return api.SessionMessagePage{}, fmt.Errorf("offset must be within history; limit must be 1..1000")
	}
	page := r.services.Sessions.SessionMessagesPage
	if r.isClosed() {
		return api.SessionMessagePage{}, api.NewError(api.ErrorClosed, "session_messages_page", "closed")
	}
	if page == nil {
		return api.SessionMessagePage{}, api.NewError(api.ErrorUnsupported, "session_messages_page", "session message paging unavailable")
	}
	return page(offset, limit)
}

func (r *Runtime) SessionHistoryWindow(before, limit int) (api.SessionHistoryWindow, error) {
	if before < 0 || limit < 1 || limit > 1000 {
		return api.SessionHistoryWindow{}, fmt.Errorf("invalid history cursor or limit")
	}
	callback := r.services.Sessions.HistoryWindow
	if r.isClosed() {
		return api.SessionHistoryWindow{}, api.NewError(api.ErrorClosed, "history_window", "closed")
	}
	if callback == nil {
		return api.SessionHistoryWindow{}, api.NewError(api.ErrorUnsupported, "history_window", "session history paging unavailable")
	}
	return callback(before, limit)
}

func (r *Runtime) SessionActivityReader() api.SessionActivityReader {
	if r.isClosed() {
		return nil
	}
	return r.services.Sessions.Activity
}
