package shell

import (
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
)

func TestProcessInspectionScopesHandlesAndPreservesLogCursors(t *testing.T) {
	s := &ShellTool{}
	r := s.registryOnce()
	defer r.cancel()
	for _, row := range []struct{ owner, id, actor string }{{"parent", "main", ""}, {"parent\x00worker", "nested", "worker"}, {"parent2", "elsewhere", ""}} {
		task := &shellTask{id: row.id, actor: row.actor, owner: row.owner, name: "build", managed: true, startedAt: time.Now(), logs: []byte("line"), logEnd: 4, watchOffset: 1, observedOffset: 2}
		r.tasks[reservationKey(row.owner, task.name)] = task
	}
	rows := s.Inspect("parent", "nested")
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		switch row.ID {
		case "main":
			if row.Actor != "" || row.LogTail != "" {
				t.Fatal(row)
			}
		case "nested":
			if row.Actor != "worker" || row.LogTail != "line" {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
	task := r.tasks[reservationKey("parent\x00worker", "build")]
	if task.watchOffset != 1 || task.observedOffset != 2 {
		t.Fatal("inspection consumed the worker's output")
	}
	if ok, err := s.StopInspected("parent2", "nested"); ok || err != nil {
		t.Fatal("matched a handle in another session")
	}
	task.id = "replacement"
	if ok, err := s.StopInspected("parent", "nested"); ok || err != nil {
		t.Fatal("a stale handle matched a replacement with the same name")
	}
}

func TestOnlyManagedLaunchesRecordExitWithoutPolling(t *testing.T) {
	registry := newTaskRegistry()
	defer testutil.Cleanup(t, registry.shutdown)
	type event struct {
		session string
		row     protocol.ShellProcess
	}
	events := make(chan event, 8)
	req := startRequest{
		owner: "parent\x00worker", actor: "worker", directory: t.TempDir(),
		host: true, sampleWait: time.Second, command: "printf quick",
		execution: protocol.ExecutionIdentity{RunID: "run", AttemptID: "first"}, callID: "launch",
		record: func(session string, row protocol.ShellProcess) { events <- event{session, row} },
	}
	if _, err := registry.start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-events:
		t.Fatal("foreground call archived", got)
	default:
	}
	req.sampleWait = time.Millisecond
	req.command = "sleep 0.2; printf finished; exit 7"
	if _, err := registry.start(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	id := ""
	for {
		select {
		case got := <-events:
			row := got.row
			if got.session != "parent" || row.Actor != "worker" || row.AttemptID != "first" || row.CallID != "launch" {
				t.Fatal(got)
			}
			if id == "" {
				if row.Status != "running" || row.ID == "" {
					t.Fatal(row)
				}
				id = row.ID
			}
			if row.ID != id {
				t.Fatal("launch id changed", row)
			}
			if row.Status == "failed" && row.LogTail == "finished" {
				if row.ExitCode != 7 || row.EndedAt.Before(row.StartedAt) {
					t.Fatal(row)
				}
				return
			}
		case <-timer.C:
			t.Fatal("missing terminal record")
		}
	}
}
