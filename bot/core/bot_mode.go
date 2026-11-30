package core

import (
	"context"
	"fmt"
	"slices"

	"nekocode/mode"
)

func (b *Bot) InteractionMode() mode.ID {
	if id := b.interactionMode.Load(); id != nil && *id != "" {
		return mode.ID(*id)
	}
	return mode.Standard
}

func (b *Bot) storeInteractionMode(id string) { b.interactionMode.Store(&id) }

func (b *Bot) InteractionModes() []mode.Definition {
	return slices.DeleteFunc(mode.Definitions(), func(d mode.Definition) bool {
		return b.checkRoleMode(d.ID) != nil
	})
}

func (b *Bot) checkRoleMode(id mode.ID) error {
	if id == mode.SuperAgent && b.role != nil {
		return fmt.Errorf("role %q cannot delegate in %s mode; select standard or plan", b.role.Name, id)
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
	previous := b.InteractionMode()
	if err := b.setInteractionMode(id); err != nil {
		return err
	}
	if err := b.saveSession(); err != nil {
		b.storeInteractionMode(string(previous))
		return err
	}
	return nil
}

func (b *Bot) setInteractionMode(id mode.ID) error {
	if err := b.checkRoleMode(id); err != nil {
		return err
	}
	d, err := mode.Resolve(id)
	if err != nil {
		return err
	}
	b.storeInteractionMode(string(d.ID))
	return nil
}

func (b *Bot) ResolveInteractionMode(input string) (mode.Snapshot, error) {
	id := b.InteractionMode()
	if mode.OneShot(input) {
		id = mode.Plan
	}
	if err := b.checkRoleMode(id); err != nil {
		return mode.Snapshot{}, err
	}
	d, err := mode.Resolve(id)
	if err != nil {
		return mode.Snapshot{}, err
	}
	if _, err := interactionStrategy(d.Strategy); err != nil {
		return mode.Snapshot{}, err
	}
	return d.Snapshot, nil
}
