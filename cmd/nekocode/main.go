package main

import (
	"context"
	"fmt"
	"log"
	utilfs "nekocode/internal/fs"
	modelcatalog "nekocode/provider/catalog"
	"os"
	"os/signal"
	"syscall"

	"nekocode/adapter/acp"
	"nekocode/adapter/headless"
	"nekocode/client/tui"
	"nekocode/cmd/internal/offline"
)

func main() {
	if handled, exitCode := tui.RunClipboardHelper(); handled {
		os.Exit(exitCode)
	}
	if _, err := utilfs.UserHomeDir(); err != nil {
		log.Fatal(err)
	}
	if handled, err := offline.Run(context.Background(), os.Args[1:], os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	catalogCtx, cancelCatalog := context.WithCancel(context.Background())
	defer cancelCatalog()
	modelcatalog.RefreshInBackground(catalogCtx)
	if len(os.Args) >= 2 && os.Args[1] == "--acp" {
		options := acp.ServerOptions{}
		for _, arg := range os.Args[2:] {
			switch arg {
			case "--allow-client-mcp":
				options.AllowClientMCP = true
			default:
				log.Fatalf("unknown ACP option: %s", arg)
			}
		}
		if err := acp.RunStdioWithOptions(context.Background(), options); err != nil {
			log.Fatal(err)
		}
		return
	}
	options, selected, err := headless.ParseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if selected {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := headless.RunStdio(ctx, options); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(headless.ExitCode(err))
		}
		return
	}
	if err := tui.RunWithRole(options.RolePath); err != nil {
		log.Fatal(err)
	}
}
