package taskpanel

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type interruptedExport struct{ replacement string }

func (r interruptedExport) ExportSubagentOutputs(_ context.Context, _, _ string, w io.Writer) error {
	if r.replacement != "" {
		if err := os.Remove(r.replacement); err != nil {
			return err
		}
		if err := os.WriteFile(r.replacement, []byte("replacement"), 0600); err != nil {
			return err
		}
	}
	return io.ErrUnexpectedEOF
}

func TestInterruptedTaskExportOnlyRemovesOwnFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report")
	if err := exportTaskOutput(interruptedExport{}, "s", "child", path); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("left a partial export: %v", err)
	}
	if runtime.GOOS == "windows" {
		return // The open output handle denies replacement on Windows.
	}
	if err := exportTaskOutput(interruptedExport{path}, "s", "child", path); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatalf("concurrent replacement lost: %q %v", data, err)
	}
}
