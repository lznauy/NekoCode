// Package offline handles CLI commands that do not open a session.
package offline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"nekocode/cmd/internal/rolecmd"
	"nekocode/internal/config"
	"nekocode/runtime/standard"
	"nekocode/session"
)

func Run(ctx context.Context, args []string, out io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "session":
		if len(args) != 3 || args[1] != "export" {
			return true, errors.New("usage: session export <session-id>")
		}
		return true, session.ExportConversation(ctx, args[2], out)
	case "role":
		return true, rolecmd.Run(ctx, args[1:], out)
	case "model":
		if !slices.Equal(args[1:], []string{"list", "--json"}) {
			return true, errors.New("usage: model list --json")
		}
		cfg, err := config.LoadForRole(false)
		if err != nil {
			return true, err
		}
		return true, json.NewEncoder(out).Encode(map[string]any{"models": standard.ConfiguredModels(*cfg), "active": cfg.Active})
	}
	return false, nil
}
