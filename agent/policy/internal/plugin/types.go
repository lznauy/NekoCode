package plugin

import (
	"time"

	"nekocode/agent/policy/contract"
)

type Event = contract.Event
type Hint = contract.Hint
type Result = contract.Result

type Hook struct {
	Name          string
	Point         contract.Point
	Once          bool
	SessionScoped bool
	Guard         bool
	Timeout       time.Duration
	On            func(Event) *Result
}
