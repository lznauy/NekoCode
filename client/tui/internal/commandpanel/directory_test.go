package commandpanel

import (
	"testing"

	"nekocode/client/tui/components"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/client/tui/styles"
	rt "nekocode/runtime"
)

type stopSource struct {
	MenuSource
	taskpanel.BackgroundController
	session string
}

func (s *stopSource) CurrentSessionID() string { return s.session }
func (s *stopSource) BackgroundTasks(string) ([]rt.BackgroundTask, error) {
	return []rt.BackgroundTask{{ID: "worker", Status: "running"}}, nil
}

func TestStopQueryBelongsToOneMenuAndSession(t *testing.T) {
	src := &stopSource{session: "first"}
	style := styles.DefaultStyles()
	suggestions := components.NewSuggestions(&style)
	input := components.NewInput(80)
	input.SetValue("/task")
	var d Directory
	open := func() StopMenuLoaded {
		t.Helper()
		d.menu(src, suggestions.Language, src.session, rt.CommandMenu{}, "/task")
		if d.stop == nil || d.stop.session != src.session || d.stop.available {
			t.Fatal("reused previous session's stop state")
		}
		cmd := d.StartStopQuery(src, suggestions, input)
		if cmd == nil || d.StartStopQuery(src, suggestions, input) != nil {
			t.Fatal("expected one deferred query per open menu")
		}
		return cmd().(StopMenuLoaded)
	}
	late := open()
	d.Close(suggestions)
	current := open()
	if d.ApplyStop(late, src, suggestions, input) || d.stop.available {
		t.Fatal("late result changed the reopened menu")
	}
	src.session = "second"
	if d.ApplyStop(current, src, suggestions, input) || d.stop.available {
		t.Fatal("result crossed session change")
	}
	if !d.ApplyStop(open(), src, suggestions, input) || !d.stop.available {
		t.Fatal("current query was ignored")
	}
}
