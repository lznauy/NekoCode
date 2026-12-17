package acp

import (
	"context"
	"fmt"
	"os"

	"nekocode/internal/cleanup"
	"nekocode/internal/stdio"
	"nekocode/runtime/standard"
)

// RunStdio starts the standard NekoCode runtime as an ACP agent on stdin/stdout.
func RunStdio(ctx context.Context) error {
	return RunStdioWithOptions(ctx, ServerOptions{})
}

// RunStdioWithOptions starts the standard runtime with explicit ACP options.
func RunStdioWithOptions(ctx context.Context, options ServerOptions) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("acp: get working directory: %w", err)
	}
	runtime, err := standard.New()
	if err != nil {
		return err
	}
	defer cleanup.Close(runtime)
	in, out, restore, err := stdio.Streams()
	if err != nil {
		return fmt.Errorf("acp: prepare standard streams: %w", err)
	}
	defer restore()
	defer cleanup.Close(in)
	defer cleanup.Close(out)
	return ServeWithOptions(ctx, in, out, runtime, cwd, options)
}
