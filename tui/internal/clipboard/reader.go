package clipboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"nekocode/internal/attachment"
)

const maxClipboardTextBytes = 1 << 20

var ErrNoData = errors.New("clipboard contains no matching data")

// ReadPaste prefers an image and falls back to text when the clipboard has no image.
func ReadPaste(ctx context.Context) (image []byte, text string, err error) {
	data, err := read(ctx, imageFormat, attachment.MaxImageBytes)
	if !errors.Is(err, ErrNoData) {
		return data, "", err
	}
	data, err = read(ctx, textFormat, maxClipboardTextBytes)
	return nil, string(data), err
}

func read(ctx context.Context, format string, limit int64) ([]byte, error) {
	if format != imageFormat && format != textFormat {
		return nil, fmt.Errorf("unsupported clipboard format %q", format)
	}
	// WSL's Linux display clipboard may not contain Windows screenshots.
	// Read the host clipboard directly instead of starting a Linux helper.
	if useWindowsClipboard() {
		return readWindowsClipboard(ctx, format, limit)
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, executable)
	cmd.Env = append(os.Environ(), helperEnv+"="+format, "GOMEMLIMIT=64MiB")
	return readCommand(ctx, cmd, format, limit)
}

func readCommand(ctx context.Context, cmd *exec.Cmd, format string, limit int64) ([]byte, error) {
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, tooLarge, readErr := readBounded(stdout, limit)
	if tooLarge && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if tooLarge {
		return nil, fmt.Errorf("clipboard %s exceeds %d MiB limit", format, limit>>20)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("读取剪贴板超时或已取消：%w", ctx.Err())
	}
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == noDataExit {
			return nil, ErrNoData
		}
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return nil, errors.New(message)
		}
		return nil, waitErr
	}
	if len(data) == 0 {
		return nil, ErrNoData
	}
	return data, nil
}

func readBounded(reader io.Reader, limit int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return nil, true, nil
	}
	return data, false, nil
}
