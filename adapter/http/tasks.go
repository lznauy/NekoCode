package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"

	controlruntime "nekocode/runtime"
)

// Bind each route to the exact capability it uses. Only collection reads
// can fall back to the session currently selected in the client.
func (s *Server) taskRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /tasks", collection(s, listTasks))
	mux.HandleFunc("GET /background", collection(s, backgroundOverview))
	mux.HandleFunc("GET /demands", collection(s, func(rt interface {
		BackgroundDemands(string) ([]controlruntime.BackgroundDemand, error)
	}, parent string, _ *http.Request) (any, error) {
		return rt.BackgroundDemands(parent)
	}))

	mux.HandleFunc("GET /tasks/{taskID}/history", taskAction(s, func(rt interface {
		SubagentHistory(string, string, int, int) (controlruntime.SubagentHistoryPage, error)
	}, parent string, r *http.Request) (any, error) {
		return rt.SubagentHistory(parent, r.PathValue("taskID"), taskInt(r, "before", 0), taskInt(r, "limit", 50))
	}))
	mux.HandleFunc("GET /tasks/{taskID}/attempts", taskAction(s, func(rt controlruntime.SubagentAttemptReader, parent string, r *http.Request) (any, error) {
		return rt.SubagentAttempts(parent, r.PathValue("taskID"), taskInt(r, "before", 0), taskInt(r, "limit", 50))
	}))
	mux.HandleFunc("GET /tasks/{taskID}/output", taskAction(s, func(rt controlruntime.SubagentOutputReader, parent string, r *http.Request) (any, error) {
		return rt.SubagentToolOutput(parent, r.PathValue("taskID"), taskInt(r, "sequence", 0), taskNumber(r.URL.Query().Get("offset"), 0, 64))
	}))
	mux.HandleFunc("GET /tasks/{taskID}/search", taskAction(s, func(rt interface {
		SearchSubagentOutputs(context.Context, string, string, string, int, int) (controlruntime.TaskSearchPage, error)
	}, parent string, r *http.Request) (any, error) {
		return rt.SearchSubagentOutputs(r.Context(), parent, r.PathValue("taskID"), r.URL.Query().Get("query"), taskInt(r, "after", 0), taskInt(r, "limit", 20))
	}))
	mux.HandleFunc("GET /tasks/{taskID}/export", sessionHandler(s, exportTask))
	mux.HandleFunc("DELETE /tasks/{taskID}", taskAction(s, func(rt interface {
		DeleteSubagent(context.Context, string, string) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.DeleteSubagent(r.Context(), parent, r.PathValue("taskID"))
	}))
	mux.HandleFunc("POST /background/stop", taskAction(s, func(rt interface {
		StopBackgroundTasks(context.Context, string) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.StopBackgroundTasks(r.Context(), parent)
	}))
	mux.HandleFunc("POST /background/{taskID}/retry", taskAction(s, func(rt interface {
		RetryBackgroundNotification(context.Context, string, string) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.RetryBackgroundNotification(r.Context(), parent, r.PathValue("taskID"))
	}))
	mux.HandleFunc("POST /background/{taskID}/cancel", taskAction(s, func(rt interface {
		CancelBackgroundTask(context.Context, string, string) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.CancelBackgroundTask(r.Context(), parent, r.PathValue("taskID"))
	}))
	mux.HandleFunc("POST /demands/{demandID}/resume", taskAction(s, func(rt interface {
		ResumeBackgroundDemand(context.Context, string, controlruntime.RunID) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.ResumeBackgroundDemand(r.Context(), parent, controlruntime.RunID(r.PathValue("demandID")))
	}))
	mux.HandleFunc("POST /demands/{demandID}/discard", taskAction(s, func(rt interface {
		DiscardBackgroundDemand(context.Context, string, controlruntime.RunID) error
	}, parent string, r *http.Request) (any, error) {
		return nil, rt.DiscardBackgroundDemand(r.Context(), parent, controlruntime.RunID(r.PathValue("demandID")))
	}))
	mux.HandleFunc("POST /background/{taskID}/append", sessionHandler(s, appendTask))
}

func collection[T any](s *Server, read func(T, string, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rt, ok := s.rt.(T)
		if !ok {
			writeError(w, 501, "task management unavailable")
			return
		}
		parent := r.URL.Query().Get("session_id")
		if parent == "" {
			selected, ok := s.rt.(interface{ CurrentSessionID() string })
			if !ok {
				writeError(w, 400, "session_id is required")
				return
			}
			parent = selected.CurrentSessionID()
		}
		v, err := read(rt, parent, r)
		taskResponse(w, v, err)
	}
}

func sessionHandler[T any](s *Server, handle func(T, string, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rt, ok := s.rt.(T)
		if !ok {
			writeError(w, 501, "task management unavailable")
			return
		}
		parent := r.URL.Query().Get("session_id")
		if parent == "" {
			writeError(w, 400, "session_id is required")
			return
		}
		handle(rt, parent, w, r)
	}
}

func taskAction[T any](s *Server, action func(T, string, *http.Request) (any, error)) http.HandlerFunc {
	return sessionHandler(s, func(rt T, parent string, w http.ResponseWriter, r *http.Request) {
		v, err := action(rt, parent, r)
		taskResponse(w, v, err)
	})
}

func taskInt(r *http.Request, key string, fallback int64) int {
	return int(taskNumber(r.URL.Query().Get(key), fallback, strconv.IntSize))
}

func taskResponse(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	if value == nil {
		value = map[string]bool{"ok": true}
	}
	writeJSON(w, 200, value)
}

func taskNumber(raw string, fallback int64, bits int) int64 {
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, bits)
	if err != nil {
		return -1
	}
	return v
}

func listTasks(rt interface {
	Subagents(controlruntime.SubagentFilter) (controlruntime.SubagentPage, error)
}, parent string, r *http.Request) (any, error) {
	q := r.URL.Query()
	attention := false
	if q.Has("attention_only") {
		var err error
		attention, err = strconv.ParseBool(q.Get("attention_only"))
		if err != nil {
			return nil, fmt.Errorf("invalid attention_only")
		}
	}
	return rt.Subagents(controlruntime.SubagentFilter{
		AttentionOnly: attention, AllSessions: q.Get("all") == "1", SessionID: parent, GroupID: q.Get("group_id"),
		Query: q.Get("query"), Status: q.Get("status"), Offset: int(taskNumber(q.Get("offset"), 0, strconv.IntSize)), Limit: int(taskNumber(q.Get("limit"), 50, strconv.IntSize)),
	})
}

func backgroundOverview(rt interface {
	BackgroundTasks(string) ([]controlruntime.BackgroundTask, error)
	BackgroundUsage(string) (controlruntime.BackgroundUsage, error)
}, parent string, _ *http.Request) (any, error) {
	tasks, err := rt.BackgroundTasks(parent)
	if err != nil {
		return nil, err
	}
	usage, err := rt.BackgroundUsage(parent)
	return map[string]any{"tasks": tasks, "usage": usage}, err
}

func appendTask(rt interface {
	AppendBackgroundTask(context.Context, string, string, string) error
}, parent string, w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		Text string `json:"text"`
	}
	err := decodeJSON(r, &req)
	if err == nil {
		err = rt.AppendBackgroundTask(r.Context(), parent, r.PathValue("taskID"), req.Text)
	}
	taskResponse(w, nil, err)
}

func exportTask(rt interface {
	ExportSubagentOutputs(context.Context, string, string, io.Writer) error
}, parent string, w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("taskID")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="task-output.txt"`)
	w.Header().Set("Trailer", "X-Export-Error")
	stream := &taskExportWriter{ResponseWriter: w}
	err := rt.ExportSubagentOutputs(r.Context(), parent, id, stream)
	if err != nil {
		if !stream.started {
			w.Header().Del("Content-Disposition")
			w.Header().Del("Trailer")
			writeRuntimeError(w, err)
		} else {
			w.Header().Set("X-Export-Error", fmt.Sprintf("incomplete: %v", err))
		}
	}
}

type taskExportWriter struct {
	http.ResponseWriter
	started bool
}

func (w *taskExportWriter) Write(p []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(p)
}
