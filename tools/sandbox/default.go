package sandbox

import (
	"context"

	"nekocode/tools/sandbox/impl"
)

func Start(ctx context.Context, command string, profile Profile) (*Process, error) {
	return impl.Start(ctx, command, profile)
}

func StartHostIn(ctx context.Context, command, directory string) (*Process, error) {
	return impl.StartHostIn(ctx, command, directory)
}

func IsAvailable() bool { return impl.IsAvailable() }

func SupportsReadHiding() bool { return impl.SupportsReadHiding() }

func DefaultSensitiveReadPaths() []string { return impl.DefaultSensitiveReadPaths() }
