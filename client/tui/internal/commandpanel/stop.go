package commandpanel

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"nekocode/agent/mode"
	"nekocode/client/tui/components"
	"nekocode/client/tui/internal/taskpanel"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
)

// Read the full session, including work outside the current task browser page.
type batchStopWork struct {
	coordination bool
	tasks        []controlruntime.BackgroundTask
	demands      []controlruntime.BackgroundDemand
}

func readBatchStopWork(rt taskpanel.BackgroundController, session string) (batchStopWork, error) {
	var work batchStopWork
	if session == "" || session != rt.CurrentSessionID() {
		return work, nil
	}
	if source, ok := rt.(interface {
		Status() controlruntime.RuntimeStatus
		InteractionMode() controlruntime.InteractionMode
	}); ok {
		work.coordination = source.Status().ActiveRun != "" && source.InteractionMode().Selected == mode.SuperAgent
	}
	var err error
	work.tasks, err = rt.BackgroundTasks(session)
	if err == nil {
		if inbox, ok := rt.(taskpanel.DemandController); ok {
			work.demands, err = inbox.BackgroundDemands(session)
		}
	}
	return work, err
}

func (w batchStopWork) available() bool {
	return w.coordination || slices.ContainsFunc(w.tasks, controlruntime.BackgroundTask.Unsettled) ||
		slices.ContainsFunc(w.demands, func(d controlruntime.BackgroundDemand) bool { return d.Unsettled() })
}

func BatchStopTargets(source taskpanel.BackgroundController, lang i18n.Language, session string) ([]string, error) {
	work, err := readBatchStopWork(source, session)
	if err != nil {
		return nil, err
	}
	var lines []string
	if work.coordination {
		lines = append(lines, lang.Text("当前协调轮次", "Current coordination turn"))
	}
	for _, row := range work.tasks {
		if row.Unsettled() {
			lines = append(lines, row.ID+" · "+taskpanel.Status(lang, row.Status)+" · "+row.Title)
		}
	}
	for _, d := range work.demands {
		if d.Unsettled() {
			lines = append(lines, string(d.ID)+" · "+d.Input.Text)
		}
	}
	return lines, nil
}

type stopMenuQuery struct {
	session            string
	started, available bool
}

type StopMenuLoaded struct {
	query     *stopMenuQuery
	available bool
}

func (d *Directory) inStopMenu(suggestions *components.Suggestions, input *components.Input) bool {
	if suggestions.IsMenu() {
		return d.Page == "/" || strings.EqualFold(d.Page, "/help")
	}

	value := input.UntrimmedValue()
	return strings.HasPrefix(value, "/") && strings.HasPrefix("/tasks-stop", value)
}

func (d *Directory) StartStopQuery(source MenuSource, suggestions *components.Suggestions, input *components.Input) tea.Cmd {
	q := d.stop
	if q == nil {
		return nil
	}
	if !d.inStopMenu(suggestions, input) {
		d.stop = nil
		return nil
	}
	if q.started {
		return nil
	}
	q.started = true
	reader, ok := source.(taskpanel.BackgroundController)
	if !ok {
		d.stop = nil
		return nil
	}
	return func() tea.Msg {
		work, err := readBatchStopWork(reader, q.session)
		return StopMenuLoaded{q, err == nil && work.available()}
	}
}

func (d *Directory) ApplyStop(msg StopMenuLoaded, source MenuSource, suggestions *components.Suggestions, input *components.Input) bool {
	q := msg.query
	reader, ok := source.(taskpanel.BackgroundController)
	if q == nil || q != d.stop || !ok || q.session != reader.CurrentSessionID() {
		return false
	}
	q.available = msg.available
	return q.available && d.inStopMenu(suggestions, input)
}
