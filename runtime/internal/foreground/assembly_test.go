package foreground

import (
	"nekocode/runtime/api"
	"nekocode/runtime/internal/background"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/eventbus"
)

func New(runner api.Runner, services api.ServiceGroups) *Runtime {
	host := &struct{ *Runtime }{}
	rt, _, _ := Assemble(runner, services, eventbus.NewEventBus(), connectors.NewManager(host), background.New)
	host.Runtime = rt
	return rt
}
