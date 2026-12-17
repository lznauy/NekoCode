package app

import (
	"context"
	"fmt"
	"slices"

	"nekocode/agent/mode"
)

func (b *Bot) InteractionMode() mode.ID {
	if store := b.sessions.store; store != nil {
		if id := store.CurrentInteractionMode(); id != "" {
			return mode.ID(id)
		}
	}
	return mode.Standard
}

func (b *Bot) InteractionModes() []mode.Definition {
	return slices.DeleteFunc(mode.Definitions(), func(d mode.Definition) bool {
		return b.role.checkMode(d.ID) != nil
	})
}

func (r *mainRole) checkMode(id mode.ID) error {
	if id == mode.SuperAgent && r.declared != nil {
		return fmt.Errorf("role %q cannot delegate in %s mode; select standard or plan", r.declared.Name, id)
	}
	return nil
}

// SetInteractionMode is the external mutation boundary. Commands already hold
// the operation gate and use the internal setter instead of recursively acquiring it.
func (b *Bot) SetInteractionMode(id mode.ID) error {
	if err := b.operations.acquire(context.Background(), foregroundOperation); err != nil {
		return err
	}
	defer b.operations.release()
	_, release, err := b.beginCurrentWrite(context.Background())
	if err != nil {
		return err
	}
	defer release()
	return b.setInteractionMode(id)
}

// Commands and external mutations both hold the session writer here. Publish
// the mode with its snapshot so a failed save cannot change the live policy.
func (b *Bot) setInteractionMode(id mode.ID) error {
	if err := b.role.checkMode(id); err != nil {
		return err
	}
	d, err := mode.Resolve(id)
	if err != nil {
		return err
	}
	snapshot := b.captureCurrentSession()
	snapshot.InteractionMode = string(d.ID)
	return b.sessions.persist(snapshot)
}

func (b *Bot) ResolveInteractionMode(input string) (mode.Snapshot, error) {
	d, err := b.runMode(context.Background(), input)
	return d.Snapshot, err
}

// A captured mode is immutable. Only fresh input can request a one-shot mode.
func (b *Bot) runMode(ctx context.Context, input string) (mode.Definition, error) {
	var d mode.Definition
	var err error
	if captured, ok := mode.FromContext(ctx); ok {
		d, err = mode.Validate(captured)
	} else {
		id := b.InteractionMode()
		if mode.OneShot(input) {
			id = mode.Plan
		}
		d, err = mode.Resolve(id)
	}
	if err != nil {
		return mode.Definition{}, err
	}
	if err := b.role.checkMode(d.ID); err != nil {
		return mode.Definition{}, err
	}
	if err := validateStrategy(d.Strategy); err != nil {
		return mode.Definition{}, err
	}
	return d, nil
}

func validateStrategy(strategy mode.Strategy) error {
	switch strategy {
	case mode.Direct, mode.Delegated:
		return nil
	default:
		return fmt.Errorf("execution strategy %q is unavailable", strategy)
	}
}
