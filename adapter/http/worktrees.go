package httpapi

import (
	"net/http"
	"strconv"

	rt "nekocode/runtime"
)

func (s *Server) worktreeRoutes(mux *http.ServeMux) {
	route := func(pattern, action string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			m, ok := s.rt.(rt.WorktreeManager)
			if !ok || !s.rt.Capabilities().Worktrees {
				writeError(w, 501, "worktree management unavailable")
				return
			}
			query := r.URL.Query()
			q := rt.WorktreeRequest{Action: action, TaskID: r.PathValue("taskID"), SessionID: query.Get("session_id")}
			switch action {
			case "list":
				if query.Has("all") {
					all, err := strconv.ParseBool(query.Get("all"))
					if err != nil {
						writeError(w, 400, "invalid all flag")
						return
					}
					q.All = all
				}
			case "prune":
				var body struct {
					Execute       bool   `json:"execute"`
					DiscardTarget string `json:"discard_target"`
				}
				if err := decodeOptionalJSON(r, &body); err != nil {
					writeDecodeError(w, err)
					return
				}
				q.Execute, q.DiscardTarget = body.Execute, body.DiscardTarget
			case "diff":
				q.Cursor = query.Get("cursor")
			case "apply":
				var body struct {
					PatchID string `json:"patch_id"`
				}
				if err := decodeJSON(r, &body); err != nil {
					writeDecodeError(w, err)
					return
				}
				q.PatchID = body.PatchID
			case "remove":
				var body struct {
					Discard bool `json:"discard"`
				}
				if err := decodeOptionalJSON(r, &body); err != nil {
					writeDecodeError(w, err)
					return
				}
				q.Discard = body.Discard
			}
			result, err := m.Worktree(r.Context(), q)
			taskResponse(w, result, err)
		})
	}
	route("GET /worktrees", "list")
	route("POST /worktrees/prune", "prune")
	route("GET /worktrees/{taskID}/diff", "diff")
	route("GET /worktrees/{taskID}/verify", "verify")
	route("POST /worktrees/{taskID}/apply", "apply")
	route("DELETE /worktrees/{taskID}", "remove")
}
