package runcontrol

import "context"

// Gate is the single exclusion boundary for run admission, session and
// configuration changes, background scheduling and shutdown. NewGate initializes it
// with capacity one. Waiting needs no timer or helper goroutine.
type Gate chan struct{}

func NewGate() Gate { return make(Gate, 1) }

func (g Gate) Lock() { g <- struct{}{} }
func (g Gate) Unlock() {
	select {
	case <-g:
	default:
		panic("runtime: unlock of unlocked mutation gate")
	}
}

func (g Gate) TryLock() bool {
	select {
	case g <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g Gate) LockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case g <- struct{}{}:
		// Cancellation and acquisition may become ready together. Do not let
		// a cancelled operation enter or retain the exclusion boundary.
		if err := ctx.Err(); err != nil {
			g.Unlock()
			return err
		}
		return nil
	}
}
