package command

import (
	"context"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/tools/permission"
)

func TestPermissionCommandSwitchesMode(t *testing.T) {
	var current permission.Mode
	var writes int
	h := New(Deps{
		PermissionOptions: func() (permission.Mode, bool) { return current, true },
		SetPermissionMode: func(next permission.Mode) bool {
			writes++
			current = next
			return true
		},
	})
	ctx := protocol.WithCommandStatusDisplay(t.Context())
	for i, want := range []permission.Mode{permission.ModeFull, permission.ModeAuto, permission.ModeManual} {
		out := commandText(t, ctx, h.Parse("/permission "+want.Name()))
		if current != want || writes != i+1 || out != "" {
			t.Fatalf("switch to %s: mode=%s writes=%d output=%q", want.Name(), current.Name(), writes, out)
		}
		status := commandText(t, ctx, h.Parse("/permission"))
		if !strings.HasPrefix(strings.ToLower(status), "permission: "+want.Name()) || writes != i+1 {
			t.Fatalf("query after %s: writes=%d output=%q", want.Name(), writes, status)
		}
	}
	if out := commandText(t, ctx, h.Parse("/permission invalid")); !strings.Contains(out, "Usage") || writes != 3 {
		t.Fatalf("invalid mode: writes=%d output=%q", writes, out)
	}
	out := commandText(t, t.Context(), h.Parse("/permission full"))
	if current != permission.ModeFull || !strings.Contains(out, "免审批") || !strings.Contains(out, "/permission manual") {
		t.Fatalf("risk feedback = %q, mode=%s", out, current.Name())
	}
}

func TestPermissionCommandUnavailableWithoutDeps(t *testing.T) {
	out := commandText(t, t.Context(), New(Deps{}).Parse("/permission full"))
	if !strings.Contains(out, "unavailable") {
		t.Fatalf("missing deps = %q", out)
	}
}

// The judge may have gone away after a menu or an availability check.
func TestPermissionAutoRejectedKeepsPreviousMode(t *testing.T) {
	available := false
	current := permission.ModeFull
	writes := 0
	h := New(Deps{
		PermissionOptions: func() (permission.Mode, bool) { return current, available },
		SetPermissionMode: func(next permission.Mode) bool {
			writes++
			if next == permission.ModeAuto {
				return false
			}
			current = next
			return true
		},
	})
	for i := range 2 {
		available = i == 1
		out := commandText(t, protocol.WithCommandStatusDisplay(t.Context()), h.Parse("/permission auto"))
		if current != permission.ModeFull || writes != i || !strings.Contains(out, "不可用") {
			t.Fatalf("rejected auto switch: mode=%s writes=%d output=%q", current.Name(), writes, out)
		}
	}
}

func TestModeCommandSwitchIsSilent(t *testing.T) {
	var selected mode.ID
	h := New(Deps{SetInteractionMode: func(id mode.ID) error {
		if _, err := mode.Resolve(id); err != nil {
			return err
		}
		selected = id
		return nil
	}})
	out := commandText(t, protocol.WithCommandStatusDisplay(context.Background()), h.Parse("/mode plan"))
	if selected != mode.Plan || out != "" {
		t.Fatalf("switch: selected=%q output=%q", selected, out)
	}
	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), h.Parse("/mode invalid"))
	if out == "" || selected != mode.Plan {
		t.Fatalf("invalid switch: selected=%q output=%q", selected, out)
	}
}
