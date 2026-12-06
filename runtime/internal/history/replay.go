package history

import (
	"context"
	"errors"
	"os"
	"slices"
	"sort"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

func (a *Archive) Replay(ctx context.Context, filter core.EventFilter) (<-chan core.Event, error) {
	if filter.RunID != "" {
		run, ok := a.Record(filter.RunID)
		if ok {
			recent := make([]core.Event, 0)
			bytes := 0
			if err := run.Walk(ctx, func(ev core.Event) {
				if !eventbus.Matches(filter, ev) {
					return
				}
				if ev.Type == core.EventCompaction {
					if p, ok := ev.Payload.(protocol.CompactionEvent); ok && p.Status == protocol.CompactionDelta {
						return
					}
				}
				// Keep the window ordered before eviction as older journals can
				// contain delayed writes. Equal sequences retain their file order.
				if len(recent) == 0 || recent[len(recent)-1].Sequence <= ev.Sequence {
					recent = append(recent, ev)
				} else {
					i := sort.Search(len(recent), func(i int) bool { return recent[i].Sequence > ev.Sequence })
					recent = slices.Insert(recent, i, ev)
				}
				bytes += eventbus.EstimateEventBytes(ev)
				// Keep at least the final record even when it alone exceeds
				// the budget, just as a single oversized history page does.
				for len(recent) > 1 && (len(recent) > 1000 || bytes > 8<<20) {
					bytes -= eventbus.EstimateEventBytes(recent[0])
					recent[0] = core.Event{}
					recent = recent[1:]
				}
			}); err != nil {
				if errors.Is(err, os.ErrNotExist) && len(a.events.History(core.EventFilter{RunID: filter.RunID})) > 0 {
					return a.events.SubscribeReplay(ctx, filter)
				}
				return nil, err
			}
			if len(recent) == 0 {
				return a.events.SubscribeReplay(ctx, filter)
			}
			return a.events.SubscribeReplayEvents(ctx, filter, recent)
		}
	}
	return a.events.SubscribeReplay(ctx, filter)
}
