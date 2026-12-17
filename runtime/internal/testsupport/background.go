package testsupport

import (
	"path/filepath"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/runtime/api"
)

func Services(root string) api.ServiceGroups {
	return api.ServiceGroups{
		Modes: api.ModesServices{
			Current: func() mode.ID { return mode.SuperAgent },
			Set:     func(mode.ID) error { return nil },
			Options: mode.Definitions,
			Resolve: func(string) (mode.Snapshot, error) {
				d, err := mode.Resolve(mode.SuperAgent)
				return d.Snapshot, err
			},
		},
		Sessions: api.SessionsServices{
			CurrentSessionID:    func() string { return "session" },
			ListSessions:        func() []api.SessionMeta { return nil },
			SessionMessages:     func() []api.DisplayMessage { return nil },
			BackgroundStatePath: func(id string) string { return filepath.Join(root, id, "background.json") },
		},
	}
}

func Await(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("background operation timed out")
	}
}
