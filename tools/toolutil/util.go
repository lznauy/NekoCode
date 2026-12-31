package toolutil

import (
	"context"
	"fmt"
	"math"
	nethttp "net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/fs"
	utilhttp "nekocode/internal/httpx"
	"nekocode/tools/workspace"
)

func StripAnsi(s string) string {
	// Fast path: skip ansi.Strip when s contains no ESC (0x1b), no invalid UTF-8
	// bytes (which could include raw C1 bytes 0x80..0x9f or overlong sequences),
	// and no UTF-8 encoded C1 controls (U+0080..U+009F).
	if !mayContainAnsi(s) {
		return s
	}
	return ansi.Strip(s)
}

func mayContainAnsi(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x80 {
			if b == '\x1b' {
				return true
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || (r >= 0x80 && r <= 0x9f) {
			return true
		}
		i += size
	}
	return false
}

func ValidatePath(path string) (string, error) {
	return workspace.Resolve(path)
}

// RequireReadablePath validates the required path argument against the active workspace.
func RequireReadablePath(ctx context.Context, args map[string]any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := RequireStringArg(args, "path")
	if err != nil {
		return "", err
	}
	return ValidatePathReadableContext(ctx, path)
}

func ValidatePathReadableContext(ctx context.Context, path string) (string, error) {
	manager := workspaceManager(ctx)
	safePath, _, allowed, err := manager.CheckRead(path)
	if err != nil {
		return "", err
	}
	if allowed {
		return safePath, nil
	}
	return "", fmt.Errorf("path %s is outside readable workspaces (roots: %s)", safePath, formatRootsForError(manager.Snapshot()))
}

func ValidatePathWritableContext(ctx context.Context, path string) (string, error) {
	return validateWritable(ctx, path, false)
}

func ValidateDirectoryWritableContext(ctx context.Context, path string) (string, error) {
	return validateWritable(ctx, path, true)
}

func validateWritable(ctx context.Context, path string, directory bool) (string, error) {
	manager := workspaceManager(ctx)
	check := manager.CheckWrite
	if directory {
		check = manager.CheckWriteDirectory
	}
	safePath, _, allowed, err := check(path)
	if err != nil {
		return "", err
	}
	if allowed {
		return safePath, nil
	}
	return "", fmt.Errorf("path %s is outside writable workspaces (roots: %s)", safePath, formatRootsForError(manager.Snapshot()))
}

// formatRootsForError lists directory roots while summarizing single-file
// grants (such as pasted images or tool output artifacts) so errors stay compact.
func formatRootsForError(roots []workspace.Root) string {
	dirs := make([]string, 0, len(roots))
	fileGrants := 0
	for _, r := range roots {
		if r.FileOnly {
			fileGrants++
			continue
		}
		dirs = append(dirs, fmt.Sprintf("%s (%s)", r.Path, r.Access))
	}
	out := "[" + strings.Join(dirs, ", ") + "]"
	if fileGrants > 0 {
		out += fmt.Sprintf(" (+%d file grants)", fileGrants)
	}
	return out
}

func workspaceManager(ctx context.Context) *workspace.Manager {
	if manager, ok := workspace.FromContext(ctx); ok {
		return manager
	}
	return workspace.New("", nil)
}

func NormalizeText(text string) string {
	text = StripAnsi(text)
	return NormalizeToLF(text)
}

func ReadSafeFileContext(ctx context.Context, path string) ([]byte, error) {
	_, data, err := ReadResolvedFileContext(ctx, path)
	return data, err
}

// ReadResolvedFileContext returns the checked path together with its contents.
func ReadResolvedFileContext(ctx context.Context, path string) (string, []byte, error) {
	safePath, err := ValidatePathReadableContext(ctx, path)
	if err != nil {
		return "", nil, err
	}
	// Mutation planning requires the full existing file. Leave room for
	// ReadRegularFile's extra byte used to detect growth past the limit.
	data, err := fs.ReadRegularFile(ctx, safePath, math.MaxInt64-1)
	return safePath, data, err
}

func NewToolHTTPClient(timeout time.Duration) *nethttp.Client {
	return &nethttp.Client{
		Transport: utilhttp.SharedTransport,
		Timeout:   timeout,
	}
}

// NormalizeToLF converts all line endings to LF.
func NormalizeToLF(text string) string {
	if strings.IndexByte(text, '\r') < 0 {
		return text
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return text
}

// ComputeFileHash returns an 8-char uppercase hex tag from normalized text.
// The hash is stable across CRLF/LF differences and trailing whitespace.
// Uses full 32-bit FNV-1a (4 billion possible values) to minimize collision risk.
func ComputeFileHash(text string) string {
	const (
		offset32 uint32 = 2166136261
		prime32  uint32 = 16777619
	)
	h := offset32
	pendingNewlines := 0
	writeLine := func(line string) {
		end := len(line)
		for end > 0 && (line[end-1] == ' ' || line[end-1] == '\t') {
			end--
		}
		if end == 0 {
			return
		}
		for range pendingNewlines {
			h ^= '\n'
			h *= prime32
		}
		pendingNewlines = 0
		for i := 0; i < end; i++ {
			h ^= uint32(line[i])
			h *= prime32
		}
	}

	lineStart := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\n' || c == '\r' {
			writeLine(text[lineStart:i])
			pendingNewlines++
			if c == '\r' && i+1 < len(text) && text[i+1] == '\n' {
				i++
			}
			lineStart = i + 1
		}
	}
	if lineStart < len(text) {
		writeLine(text[lineStart:])
	}
	return fmt.Sprintf("%08X", h)
}
