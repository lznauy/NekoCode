package eventbus

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

const defaultSubscriberBuffer = 128
const defaultSubscriberQueueLimit = 1000
const defaultEventHistoryLimit = 1000
const defaultEventHistoryBytes = 8 << 20

type EventBus struct {
	publishMu        sync.Mutex
	mu               sync.Mutex
	nextSubID        int
	nextEventID      uint64
	subscribers      map[int]*subscriber
	observers        []func(core.Event)
	orderedObservers []func(core.Event)
	recordingSink    func(core.Event) error
	observerWG       sync.WaitGroup
	history          []core.Event
	historySizes     []int
	historyLimit     int
	historyStart     int
	historyCount     int
	historyBytes     int
	closed           bool
}

type subscriber struct {
	filter core.EventFilter
	out    chan core.Event
	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	queue  []core.Event
	failed bool
}

func NewEventBus() *EventBus {
	return &EventBus{subscribers: make(map[int]*subscriber), historyLimit: defaultEventHistoryLimit}
}

func (b *EventBus) AddObserver(fn func(core.Event)) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.observers = append(b.observers, fn)
	b.mu.Unlock()
}

// AddOrderedObserver registers a synchronous projection or recording sink.
// Sinks run in publication order outside the history lock and may query History.
// They must not reenter Publish, subscribe, or Close; use AddObserver for callbacks
// that publish or subscribe.
func (b *EventBus) AddOrderedObserver(fn func(core.Event)) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.orderedObservers = append(b.orderedObservers, fn)
	b.mu.Unlock()
}

// SetRecordingSink installs the single persistence boundary. It runs before
// history/projections/delivery and must not publish, subscribe, or close the bus.
func (b *EventBus) SetRecordingSink(record func(core.Event) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recordingSink = record
}

func (b *EventBus) Subscribe(ctx context.Context, filter core.EventFilter) (<-chan core.Event, error) {
	return b.subscribeHistory(ctx, filter, false, nil)
}

func (b *EventBus) SubscribeReplay(ctx context.Context, filter core.EventFilter) (<-chan core.Event, error) {
	return b.subscribeHistory(ctx, filter, true, nil)
}

// SubscribeReplayEvents seeds one subscriber without putting archived payloads
// in the shared history cache. The caller bounds the supplied recent window.
func (b *EventBus) SubscribeReplayEvents(ctx context.Context, filter core.EventFilter, events []core.Event) (<-chan core.Event, error) {
	return b.subscribeHistory(ctx, filter, true, events)
}

func (b *EventBus) subscribeHistory(ctx context.Context, filter core.EventFilter, replay bool, recorded []core.Event) (<-chan core.Event, error) {
	if b == nil {
		return nil, fmt.Errorf("runtime: nil event bus")
	}
	// Register and seed replay between publications, after their synchronous
	// projections finish, so no subscriber can observe an uncommitted event.
	b.publishMu.Lock()
	defer b.publishMu.Unlock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, fmt.Errorf("runtime: event bus closed")
	}
	if err := ctx.Err(); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	filter.Types = slices.Clone(filter.Types)
	filter.Sources = slices.Clone(filter.Sources)
	var history []core.Event
	if recorded != nil {
		history = b.recordedReplayLocked(filter, recorded)
	} else if replay {
		history = b.historyLocked(filter)
	}
	b.nextSubID++
	id := b.nextSubID
	sub := &subscriber{
		filter: filter,
		out:    make(chan core.Event, defaultSubscriberBuffer),
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	b.subscribers[id] = sub
	b.mu.Unlock()

	go func() {
		defer func() {
			close(sub.out)
			close(sub.done)
		}()
		defer func() {
			b.mu.Lock()
			if current, ok := b.subscribers[id]; ok && current == sub {
				delete(b.subscribers, id)
			}
			b.mu.Unlock()
		}()
		sub.run(ctx, history)
	}()

	return sub.out, nil
}

// A recording can miss a write or stop just before the next publication.
// Merge the retained live events while registering, giving their committed
// payloads precedence (a recording failure can amend the terminal result).
func (b *EventBus) recordedReplayLocked(filter core.EventFilter, recorded []core.Event) []core.Event {
	history := b.historyLocked(filter)
	type key struct {
		run core.RunID
		seq uint64
	}
	local := make(map[key]bool, len(history))
	for _, ev := range history {
		local[key{ev.RunID, ev.Sequence}] = true
	}
	for _, ev := range recorded {
		id := key{ev.RunID, ev.Sequence}
		if !local[id] && !isCompactionDelta(ev) && eventMatches(filter, ev) {
			history = append(history, cloneEvent(ev))
		}
	}
	if len(local) == 0 {
		return history // The archive supplies a bounded chronological window.
	}
	slices.SortStableFunc(history, func(a, b core.Event) int { return cmp.Compare(a.Sequence, b.Sequence) })
	size := 0
	for i := len(history) - 1; i >= 0; i-- {
		size += eventBytes(history[i])
		if i < len(history)-1 && (len(history)-i > defaultEventHistoryLimit || size > defaultEventHistoryBytes) {
			clear(history[:i+1])
			return history[i+1:]
		}
	}
	return history
}

func (s *subscriber) enqueue(ev core.Event) {
	s.mu.Lock()
	if s.failed {
		s.mu.Unlock()
		return
	}
	if len(s.queue) >= defaultSubscriberQueueLimit {
		if !s.filter.Reliable {
			if !mustDeliverEvent(ev) {
				s.mu.Unlock()
				return
			}
			for i, queued := range s.queue {
				if mustDeliverEvent(queued) {
					continue
				}
				copy(s.queue[i:], s.queue[i+1:])
				s.queue[len(s.queue)-1] = core.Event{}
				s.queue = s.queue[:len(s.queue)-1]
				break
			}
		}
		// If no expendable event remains, disconnect rather than silently
		// losing a control event or allowing an unbounded backlog.
		if len(s.queue) >= defaultSubscriberQueueLimit {
			s.failed = true
			s.queue = nil
			s.close()
			s.mu.Unlock()
			return
		}
	}
	s.queue = append(s.queue, cloneEvent(ev))
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscriber) next() (core.Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return core.Event{}, false
	}
	ev := s.queue[0]
	s.queue[0] = core.Event{}
	if len(s.queue) == 1 {
		s.queue = nil
	} else {
		s.queue = s.queue[1:]
	}
	return ev, true
}

func (s *subscriber) run(ctx context.Context, replay []core.Event) {
	for {
		var ev core.Event
		var ok bool
		if len(replay) > 0 {
			// Replay has its own bounded window. Reserve the live queue for
			// events published while the subscriber drains this window.
			ev, ok = replay[0], true
			replay[0] = core.Event{}
			replay = replay[1:]
		} else {
			ev, ok = s.next()
		}
		if ok {
			select {
			case s.out <- ev:
			case <-ctx.Done():
				return
			case <-s.stop:
				return
			}
			continue
		}
		select {
		case <-s.wake:
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		}
	}
}

func (s *subscriber) close() {
	s.once.Do(func() { close(s.stop) })
}

func (s *subscriber) wait() {
	<-s.done
}

func mustDeliverEvent(ev core.Event) bool {
	if ev.Type == core.EventCompaction {
		// Unknown payload shapes are not deltas and remain must-deliver, so a
		// future publisher change cannot silently drop terminal events.
		return !isCompactionDelta(ev)
	}
	switch ev.Type {
	case core.EventApprovalRequested,
		core.EventAssistantReset,
		core.EventApprovalResolved,
		core.EventQuestionRequested,
		core.EventQuestionResolved,
		core.EventRunSummary,
		core.EventRunDone,
		core.EventRunFailed,
		core.EventRunCancelled,
		core.EventSessionChanged:
		return true
	default:
		return false
	}
}

func isCompactionDelta(ev core.Event) bool {
	if ev.Type != core.EventCompaction {
		return false
	}
	p, ok := ev.Payload.(protocol.CompactionEvent)
	return ok && p.Status == protocol.CompactionDelta
}

func (b *EventBus) Publish(ev core.Event) core.Event {
	return b.PublishCommitted([]core.Event{ev}, nil)[0]
}

// PublishTaskStep keeps the public task ID stable while archiving the event
// under its original attempt. Admission-only events have no recording ID.
func (b *EventBus) PublishTaskStep(ev core.Event, recordingID core.RunID) core.Event {
	ev.RecordingRunID = &recordingID
	return b.Publish(ev)
}

// PublishCommitted commits a batch before releasing its execution replies and
// invoking ordinary observers. The callback must not block. It runs even when
// the bus is nil or closed. Ordered observers retain their non-reentrant contract.
func (b *EventBus) PublishCommitted(events []core.Event, committed func()) []core.Event {
	if b == nil {
		if committed != nil {
			committed()
		}
		return events
	}
	type notification struct {
		event     core.Event
		observers []func(core.Event)
		ordered   []func(core.Event)
	}
	notifications := make([]notification, 0, len(events))
	// One publication lock covers the entire batch, including ordered sinks.
	b.publishMu.Lock()
	for i, ev := range events {
		b.mu.Lock()
		if ev.Sequence == 0 {
			ev.Sequence = b.nextEventID + 1
		}
		b.nextEventID = max(b.nextEventID, ev.Sequence)
		if ev.ID == "" {
			ev.ID = fmt.Sprintf("evt_%d", ev.Sequence)
		}
		if ev.Version == "" {
			ev.Version = core.ProtocolVersion
		}
		if ev.Time.IsZero() {
			ev.Time = time.Now()
		}
		recordingID := ev.RecordingRunID
		ev.RecordingRunID = nil
		if b.closed {
			b.mu.Unlock()
			events[i] = ev
			continue
		}
		record := b.recordingSink
		if recordingID != nil && *recordingID == "" {
			record = nil
		}
		observers := append([]func(core.Event){}, b.observers...)
		ordered := append([]func(core.Event){}, b.orderedObservers...)
		b.observerWG.Add(len(observers) + len(ordered))
		if record != nil {
			b.observerWG.Add(1)
		}
		b.mu.Unlock()
		if record != nil {
			func() {
				defer b.observerWG.Done()
				archived := cloneEvent(ev)
				if recordingID != nil {
					archived.RunID = *recordingID
				}
				if err := record(archived); err != nil && ev.IsRunTerminal() {
					if result, ok := ev.Payload.(core.RunResult); ok {
						result.EvidenceIncomplete = true
						ev.Payload = result
					}
				}
			}()
		}
		b.mu.Lock()
		if !isCompactionDelta(ev) {
			b.appendHistoryLocked(ev)
		}
		b.mu.Unlock()
		events[i] = ev
		notifications = append(notifications, notification{event: ev, observers: observers, ordered: ordered})
	}
	for _, n := range notifications {
		for _, observer := range n.ordered {
			func() { defer b.observerWG.Done(); observer(cloneEvent(n.event)) }()
		}
		b.mu.Lock()
		for _, sub := range b.subscribers {
			if eventMatches(sub.filter, n.event) {
				sub.enqueue(n.event)
			}
		}
		b.mu.Unlock()
	}
	// Committed runs after the batch is durable, in history, and projected by
	// every ordered observer, but before ordinary observers and under the
	// publication lock. Replies released here therefore resume execution only
	// after the state they depend on is visible, while the lock keeps a
	// concurrent publisher from interleaving ahead of that state.
	if committed != nil {
		committed()
	}
	b.publishMu.Unlock()
	for _, n := range notifications {
		for _, observer := range n.observers {
			func() { defer b.observerWG.Done(); observer(cloneEvent(n.event)) }()
		}
	}
	return events
}

func (b *EventBus) History(filter core.EventFilter) []core.Event {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.historyLocked(filter)
}

// Keep the newest sequence window even when a journal contains delayed writes.
func (b *EventBus) appendHistoryLocked(ev core.Event) {
	size := eventBytes(ev)
	if size > defaultEventHistoryBytes {
		return
	}
	ev = cloneEvent(ev)
	if b.historyLimit <= 0 {
		i := len(b.history)
		for i > 0 && b.history[i-1].Sequence > ev.Sequence {
			i--
		}
		b.history = slices.Insert(b.history, i, ev)
		b.historyCount = len(b.history)
		return
	}
	if len(b.history) == 0 {
		b.history = make([]core.Event, b.historyLimit)
		b.historySizes = make([]int, b.historyLimit)
	}
	for b.historyCount > 0 && (b.historyCount == len(b.history) || b.historyBytes+size > defaultEventHistoryBytes) {
		if ev.Sequence < b.history[b.historyStart].Sequence {
			return // This event is now the oldest and would itself be evicted.
		}
		b.historyBytes -= b.historySizes[b.historyStart]
		b.history[b.historyStart] = core.Event{}
		b.historySizes[b.historyStart] = 0
		b.historyStart = (b.historyStart + 1) % len(b.history)
		b.historyCount--
	}
	index := (b.historyStart + b.historyCount) % len(b.history)
	for i := b.historyCount; i > 0; i-- {
		prev := (b.historyStart + i - 1) % len(b.history)
		if b.history[prev].Sequence <= ev.Sequence {
			break
		}
		b.history[index], b.historySizes[index] = b.history[prev], b.historySizes[prev]
		index = prev
	}
	b.history[index] = ev
	b.historySizes[index] = size
	b.historyCount++
	b.historyBytes += size
}

func (b *EventBus) historyLocked(filter core.EventFilter) []core.Event {
	out := make([]core.Event, 0, b.historyCount)
	for i := 0; i < b.historyCount; i++ {
		ev := b.history[(b.historyStart+i)%len(b.history)]
		if eventMatches(filter, ev) {
			out = append(out, cloneEvent(ev))
		}
	}
	return out
}

func (b *EventBus) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subscribers := b.subscribers
	b.subscribers = nil
	b.observers = nil
	b.orderedObservers = nil
	b.mu.Unlock()
	for _, sub := range subscribers {
		sub.close()
	}
	for _, sub := range subscribers {
		sub.wait()
	}
	b.observerWG.Wait()
}

// ImportHistory also reserves sequence numbers for events excluded by retention.
func (b *EventBus) ImportHistory(events []core.Event, through uint64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextEventID = max(b.nextEventID, through)
	for _, ev := range events {
		b.nextEventID = max(b.nextEventID, ev.Sequence)
		if !isCompactionDelta(ev) {
			b.appendHistoryLocked(ev)
		}
	}
}

func eventMatches(filter core.EventFilter, ev core.Event) bool {
	if filter.ExcludeSubagentDetails {
		switch p := ev.Payload.(type) {
		case core.ToolPayload:
			if p.SubAgentID != "" {
				return false
			}
		case protocol.SubAgentOutput:
			return false
		}
	}
	if filter.SubAgentID != "" {
		id := ""
		switch p := ev.Payload.(type) {
		case core.ToolPayload:
			id = p.SubAgentID
		case core.SubAgentPayload:
			id = p.ID
		case protocol.SubAgentOutput:
			id = p.ID
		case core.ApprovalView:
			id = p.SubAgentID
		case core.QuestionView:
			id = p.SubAgentID
		case core.InteractionQueuePayload:
			id = p.SubAgentID
		}
		if id != filter.SubAgentID {
			return false
		}
	}
	if filter.After > 0 && ev.Sequence <= filter.After {
		return false
	}
	if filter.RunID != "" && filter.RunID != ev.RunID {
		return false
	}
	if len(filter.Types) > 0 {
		found := false
		for _, typ := range filter.Types {
			if typ == ev.Type {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(filter.Sources) > 0 {
		found := false
		for _, src := range filter.Sources {
			if src == ev.Source.Kind {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Matches lets recorded replay apply the same filtering before cache budgeting.
func Matches(filter core.EventFilter, ev core.Event) bool { return eventMatches(filter, ev) }

// Detach mutable payload fields whenever an event crosses an ownership boundary.
func cloneEvent(ev core.Event) core.Event {
	switch p := ev.Payload.(type) {
	case core.ToolPayload:
		p.Input = slices.Clone(p.Input)
		p.Evidence = p.Evidence.Clone()
		ev.Payload = p
	case core.MessagePayload:
		p.Images = slices.Clone(p.Images)
		ev.Payload = p
	case core.SubAgentPayload:
		p.Skills = slices.Clone(p.Skills)
		ev.Payload = p
	case core.QuestionView:
		ev.Payload = p.Clone()
	case core.ApprovalView:
		ev.Payload = p.Clone()
	case protocol.ContextSnapshot:
		p.Segments = slices.Clone(p.Segments)
		ev.Payload = p
	case []protocol.TodoItem:
		ev.Payload = slices.Clone(p)
	default:
		ev.Payload = core.CloneJSONValue(p)
	}
	return ev
}
