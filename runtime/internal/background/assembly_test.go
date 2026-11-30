package background

import (
	"nekocode/runtime/api"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/foreground"
	"nekocode/runtime/internal/testsupport"
)

type testRuntime struct {
	coordination.TaskControl
	*foreground.Runtime
	background *Service
	events     *eventbus.EventBus
}

func newTestRuntime(runner api.Runner, services api.ServiceGroups) *testRuntime {
	rt := &testRuntime{events: eventbus.NewEventBus()}
	rt.Runtime, rt.background = foreground.Assemble(runner, services, rt.events, connectors.NewManager(rt), New)
	rt.TaskControl = rt.background
	return rt
}
func storageHost(root string) coordination.Host {
	services := testsupport.Services(root)
	return coordination.Host{Storage: coordination.TaskStorage{StatePath: services.Sessions.BackgroundStatePath}}
}
