//go:build unix

package acp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"nekocode/internal/stdio"
	"nekocode/internal/testutil"
)

func TestCodecCancellationInterruptsInheritedPipe(t *testing.T) {
	var fds [2]int
	if err := unix.Pipe(fds[:]); err != nil {
		t.Fatal(err)
	}
	original := os.NewFile(uintptr(fds[0]), "inherited-input")
	peer := os.NewFile(uintptr(fds[1]), "input-peer")
	defer testutil.Cleanup(t, original.Close)
	defer testutil.Cleanup(t, peer.Close)
	in, restore, err := stdio.Duplicate(original)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- newConnection(io.Discard).serve(ctx, in, func(context.Context, string, json.RawMessage, func()) (any, *wireError) { return nil, nil })
	}()
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("serve after cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt inherited pipe")
	}
}
