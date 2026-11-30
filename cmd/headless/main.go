// Command headless supports one-shot execution and the NDJSON host protocol.
package main

import (
	"context"
	"fmt"
	"nekocode/bot/modelcatalog"
	utilfs "nekocode/util/fs"
	"os"
	"os/signal"
	"syscall"

	"nekocode/cmd/internal/offline"
	"nekocode/headless"
)

func main() {
	if handled, err := offline.Run(context.Background(), os.Args[1:], os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"--headless"}
	}
	options, selected, err := headless.ParseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	// A role by itself selects the default persistent protocol of this executable.
	if !selected && options.RolePath != "" {
		options.InputFormat = "stream-json"
		options.OutputFormat = "stream-json"
		selected = true
	}
	if !selected {
		fmt.Fprintln(os.Stderr, "expected headless arguments; use exec for one-shot execution or --headless for a persistent connection")
		os.Exit(2)
	}
	if _, err := utilfs.UserHomeDir(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	modelcatalog.RefreshInBackground(ctx)
	if err := headless.RunStdio(ctx, options); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(headless.ExitCode(err))
	}
}
