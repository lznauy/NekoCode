package background

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/sessionlease"
	"nekocode/util/filelock"
	"nekocode/util/modelbudget"
)

// Keep the lease when a completed run or cancellation changed local state
// despite a failed write. A rolled-back proposal leaves the prior state valid.
func (b *Service) markDirtyLocked(id string) {
	if owner := b.owners[id]; owner != nil {
		owner.Dirty = true
		b.Signal()
	}
}

// acquire owns recovery and every persistent scheduler mutation. An executor,
// pending input or coordinator keeps the lease after its submitting call ends.
func (b *Service) Acquire(id string) (func(), error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, fmt.Errorf("task service closed")
	}
	b.initMapsLocked()
	if id == "" {
		b.mu.Unlock()
		return func() {}, nil
	}
	if owner := b.owners[id]; owner != nil {
		owner.Pin()
		b.mu.Unlock()
		return func() { b.dropOwnerUser(id) }, nil
	}
	b.mu.Unlock()
	b.lockMutation()
	defer b.unlockMutation()
	if b.closed {
		return nil, fmt.Errorf("task service closed")
	}
	if owner := b.owners[id]; owner != nil {
		owner.Pin()
		return func() { b.dropOwnerUser(id) }, nil
	}
	b.mu.Unlock()
	owner, err := sessionlease.Acquire(b.path(id))
	if err != nil {
		b.mu.Lock()
		return nil, err
	}
	state, err := backgroundstate.Load(b.path(id), id, b.recovery())
	b.mu.Lock()
	if err == nil {
		err = b.checkConflictsLocked(id, state)
	}
	if err == nil {
		state.RecoverOrphans()
		err = b.saveStateLocked(id, state)
	}
	if err != nil {
		owner.Close()
		return nil, err
	}
	b.install(id, state, b.detachedBudgets[id])
	delete(b.detachedBudgets, id)
	b.owners[id] = owner
	return func() { b.dropOwnerUser(id) }, nil
}

func (b *Service) dropOwnerUser(id string) {
	b.mu.Lock()
	if owner := b.owners[id]; owner != nil {
		owner.Unpin()
	}
	b.mu.Unlock()
	b.Signal()
}

func (b *Service) hasLocalSessionLocked(id string) bool {
	if b.owners[id] != nil {
		return true
	}
	for _, e := range b.entries {
		if e.SessionID == id {
			return true
		}
	}
	return false
}

// observation never joins a foreign scheduler or persists a recovery decision.
// A short ownership probe distinguishes a live remote scheduler from an orphan.
func (b *Service) observation(id string) (*Service, func(), error) {
	noop := func() {}
	b.mu.Lock()
	local := b.hasLocalSessionLocked(id)
	if b.closed {
		b.mu.Unlock()
		return nil, nil, fmt.Errorf("task service closed")
	}
	if local || id == "" {
		owner := b.owners[id]
		if owner != nil {
			owner.Pin()
		}
		b.mu.Unlock()
		if owner == nil {
			return b, noop, nil
		}
		return b, func() {
			b.mu.Lock()
			wake := owner.Unpin()
			b.mu.Unlock()
			if wake {
				b.Signal()
			}
		}, nil
	}
	budgets := b.detachedBudgets[id] // immutable after the lease is released
	b.mu.Unlock()
	path := b.path(id)
	if path == "" {
		return b, noop, nil
	}
	file, orphan, err := sessionlease.OpenSnapshot(path)
	if err != nil {
		return nil, nil, err
	}
	if file == nil {
		return &Service{host: b.host}, noop, nil
	}
	defer file.Close()
	state, err := backgroundstate.Decode(file, id, b.recovery())
	if err != nil {
		return nil, nil, err
	}
	view := &Service{host: b.host, entries: map[string]*backgroundEntry{}, demands: map[core.RunID]*backgroundstate.Demand{}, retired: map[string]api.BackgroundUsage{}, retiredByTask: map[string]map[string]api.BackgroundUsage{}}
	if orphan {
		state.RecoverOrphans()
	}
	view.install(id, state, budgets)
	return view, noop, nil
}

// The decoded snapshot is session-local. Check for collisions with other live
// sessions before installing it into the shared scheduler maps.
func (b *Service) checkConflictsLocked(sessionID string, state backgroundstate.Snapshot) error {
	for _, d := range state.Demands {
		if existing := b.demands[d.ID]; existing != nil && existing.SessionID != sessionID {
			return fmt.Errorf("invalid background demand receipt")
		}
	}
	for _, task := range state.Tasks {
		if existing := b.entries[task.ID]; existing != nil && existing.SessionID != sessionID {
			return fmt.Errorf("invalid background task ownership")
		}
	}
	return nil
}

func (b *Service) install(sessionID string, state backgroundstate.Snapshot, budgets map[string]*modelbudget.Budget) {
	b.retired[sessionID] = state.RetiredUsage
	b.retiredByTask[sessionID] = state.RetiredByTask
	for _, d := range state.Demands {
		if b.demands[d.ID] != nil {
			continue
		}
		recovered := d
		b.demands[d.ID] = &recovered
		b.demandOrder = append(b.demandOrder, d.ID)
	}
	for _, task := range state.Tasks {
		if b.entries[task.ID] == nil {
			b.entries[task.ID] = &backgroundEntry{Task: task, callBudget: budgets[task.BudgetBinding]}
			b.order = append(b.order, task.ID)
		}
	}
}

// Local waiters follow a transferred receipt even after the foreground leaves
// its session or mode. Only the new owner may change persistent status.
func (b *Service) RefreshTransferred(sessionID string) (bool, error) {
	b.mu.Lock()
	sessions := make(map[string][]*backgroundInput)
	for _, in := range b.inputs {
		if in.handedOff && (sessionID == "" || sessionID == in.sessionID) {
			sessions[in.sessionID] = append(sessions[in.sessionID], in)
		}
	}
	b.mu.Unlock()
	waiting := false
	for id, inputs := range sessions {
		view, done, err := b.observation(id)
		if err != nil {
			return false, err
		}
		var finished []*backgroundInput
		view.mu.Lock()
		for _, in := range inputs {
			d := view.demands[in.id]
			if d != nil && (d.Status == "pending" || d.Status == "queued" || d.Status == "claimed") {
				waiting = true
			} else {
				finished = append(finished, in)
			}
		}
		view.mu.Unlock()
		done()
		b.mu.Lock()
		for _, in := range finished {
			if b.pending[in.id] == in && in.handedOff {
				delete(b.pending, in.id)
				in.cancel()
				in.finish()
			}
		}
		b.inputs = slices.DeleteFunc(b.inputs, func(in *backgroundInput) bool { return b.pending[in.id] != in })
		b.mu.Unlock()
	}
	return waiting, nil
}

func (b *Service) queuedInputCountLocked() int {
	n := 0
	for _, in := range b.inputs {
		if !in.handedOff {
			n++
		}
	}
	return n
}

// Once work settles, another window may resume or delete this session.
// Receipts on disk remain authoritative on the next admission.
func (b *Service) releaseIdleOwners() error {
	b.mu.Lock()
	hasOwners := len(b.owners) != 0
	b.mu.Unlock()
	if !hasOwners {
		return nil
	}
	b.host.Gate.Lock()
	defer b.host.Gate.Unlock()
	current := b.host.Session()
	super := b.host.SuperAgent()
	scope := b.host.Role()
	b.lockMutation()
	defer b.unlockMutation()
	var persistenceErr error
	for id, owner := range b.owners {
		if owner.InUse() {
			continue
		}
		if !owner.Persistent() || b.coordinatorSession == id {
			continue
		}
		if owner.Dirty {
			if err := b.saveLocked(id); err != nil {
				persistenceErr = errors.Join(persistenceErr, err)
				continue
			}
		}
		busy := false
		for _, in := range b.pending {
			if d := b.demands[in.id]; in.sessionID == id && super && current == id && d != nil && scope.Role == d.Owner && in.acceptsDemand(d) {
				busy = true
				break
			}
		}
		for _, e := range b.entries {
			if e.SessionID == id && (e.cancel != nil || backgroundstate.Pending(e.Status) || e.work.Run != nil || super && id == current && scope.AllowsReport(e.Owner) && e.review().Ready(id)) {
				busy = true
				break
			}
		}
		if busy {
			continue
		}
		for _, in := range b.inputs {
			if in.sessionID == id && !in.handedOff {
				if in.activity == nil {
					b.mu.Unlock()
					guard, err := filelock.SessionActivity(filepath.Dir(b.path(id)), false)
					b.mu.Lock()
					if err != nil {
						return errors.Join(persistenceErr, err)
					}
					in.activity = guard
				}
				in.handedOff = true
			}
		}
		// Storage and activity guards briefly release mu. An API call that
		// joined the owner during that interval still needs its lease.
		if owner.InUse() {
			continue
		}
		owner.Close()
		delete(b.owners, id)
		b.forgetSessionLocked(id)
		// The coordinator just inspected local state. Re-enter its disk
		// observation path now that another window can take this session.
		b.Signal()
	}
	return persistenceErr
}

func (b *Service) ForgetBudgets(session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.detachedBudgets, session)
}

func (b *Service) forgetSessionLocked(id string) {
	var budgets map[string]*modelbudget.Budget
	b.order = slices.DeleteFunc(b.order, func(key string) bool {
		e := b.entries[key]
		if e.SessionID != id {
			return false
		}
		if e.callBudget != nil && e.BudgetBinding != "" && !e.Notified && e.Delivery != "stopped" {
			if budgets == nil {
				budgets = make(map[string]*modelbudget.Budget)
			}
			budgets[e.BudgetBinding] = e.callBudget
		}
		delete(b.entries, key)
		return true
	})
	if len(budgets) != 0 {
		if b.detachedBudgets == nil {
			b.detachedBudgets = make(map[string]map[string]*modelbudget.Budget)
		}
		b.detachedBudgets[id] = budgets
	}
	b.demandOrder = slices.DeleteFunc(b.demandOrder, func(key core.RunID) bool {
		if b.demands[key].SessionID != id {
			return false
		}
		delete(b.demands, key)
		return true
	})
	delete(b.retired, id)
	delete(b.retiredByTask, id)
}
