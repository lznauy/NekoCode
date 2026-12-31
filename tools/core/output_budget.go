package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/secrets"
	"nekocode/protocol"
)

// MaxOutputBytes bounds every tool's returned text, including errors. Bytes
// also provide a conservative token bound for UTF-8 text without a tokenizer.
const MaxOutputBytes = 16 * 1024

// MaxSkillOutputBytes bounds on-demand skill workflow deliveries. Skill
// documents often contain full design/workflow specifications larger than a
// single 16 KiB tool excerpt and must be delivered intact without truncation.
const MaxSkillOutputBytes = 128 * 1024

// ToolOutputBudget returns the maximum byte budget for a tool's returned text.
func ToolOutputBudget(toolName string) int {
	if toolName == "skill" {
		return MaxSkillOutputBytes
	}
	return MaxOutputBytes
}

const outputTruncated = "\n[Tool output truncated; narrow the query or read a smaller range.]\n"

// LimitOutput preserves both ends without splitting UTF-8 characters. The
// marker is included in the limit. Tiny budgets retain only a marker prefix.
func LimitOutput(content string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(content) <= limit {
		return content
	}
	if limit <= len(outputTruncated) {
		return outputTruncated[:limit]
	}
	available := limit - len(outputTruncated)
	head := (available + 1) / 2
	tail := len(content) - available/2
	for head > 0 && !utf8.RuneStart(content[head]) {
		head--
	}
	for tail < len(content) && !utf8.RuneStart(content[tail]) {
		tail++
	}
	return content[:head] + outputTruncated + content[tail:]
}

// OutputStore owns one actor's result artifacts. A configured directory lives
// inside the session; an empty directory uses a private temporary fallback.
type OutputStore struct {
	mu     sync.Mutex
	dir    string
	parent *OutputStore
	child  string
}

func NewOutputStore(dir string) *OutputStore { return &OutputStore{dir: dir} }

// Child gives a delegated actor its own namespace under the parent's store.
func (s *OutputStore) Child(name string) *OutputStore {
	return &OutputStore{parent: s, child: name}
}

func (s *OutputStore) Directory() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" && s.parent != nil {
		if s.child == "" || filepath.Base(s.child) != s.child || strings.ContainsAny(s.child, `/\\`) || s.child == "." || s.child == ".." {
			return "", fmt.Errorf("invalid output store namespace")
		}
		base, err := s.parent.Directory()
		if err != nil {
			return "", err
		}
		s.dir = filepath.Join(base, s.child)
	}
	if s.dir == "" {
		dir, err := os.MkdirTemp("", "nekocode-tool-results-")
		if err != nil {
			return "", err
		}
		s.dir = dir
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return "", err
	}
	return s.dir, nil
}

// PreserveOutput stores the full result with loaded credentials redacted.
func (s *OutputStore) PreserveOutput(content string) (string, error) {
	return s.PreserveValidatedOutput(content, nil)
}

// PreserveValidatedOutput checks the redacted bytes before creating the file.
func (s *OutputStore) PreserveValidatedOutput(content string, validate func(string) error) (string, error) {
	content = secrets.Redact(content)
	if validate != nil {
		if err := validate(content); err != nil {
			return "", err
		}
	}
	file, err := s.createOutput()
	if err != nil {
		return "", err
	}
	_, writeErr := file.WriteString(content)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return "", errors.Join(err, os.Remove(file.Name()))
	}
	return file.Name(), nil
}

// ToolOutput carries returned text and an independent artifact reference.
// Text never contains a framework-generated artifact header.
type ToolOutput struct {
	// DisplayDiff carries the committed diff for completion events when Text is a compact receipt.
	DisplayDiff string `json:"-"`
	// ChangedPath is the resolved path of a file created or changed by this invocation.
	ChangedPath string `json:"-"`
	// WorkspaceChanged records mutations with no single target, even on partial failure.
	WorkspaceChanged bool `json:"-"`
	// ReadID is a local delivery receipt, never a provider or persisted field.
	ReadID   string             `json:"-"`
	Process  ProcessObservation `json:"process,omitzero"`
	Text     string
	Artifact protocol.ToolOutputArtifact
}

// Render formats the model/UI view without encoding metadata into the contract.
func (o ToolOutput) Render() string {
	if o.Artifact.Path == "" {
		return o.Text
	}
	return ArtifactHeader(o.Artifact) + o.Text
}

// BoundOutput preserves an existing artifact when narrowing its preview.
func (s *OutputStore) BoundOutput(output ToolOutput, limit int) (ToolOutput, error) {
	output.Text = secrets.Redact(output.Text)
	var header string
	if output.Artifact.Path != "" {
		if err := s.CheckArtifact(output.Artifact); err != nil {
			return ToolOutput{}, err
		}
		header = ArtifactHeader(output.Artifact)
	}
	if len(header)+len(output.Text) <= limit {
		return output, nil
	}
	created := output.Artifact.Path == ""
	if created {
		path, err := s.PreserveOutput(output.Text)
		if err != nil {
			return ToolOutput{}, err
		}
		output.Artifact = protocol.ToolOutputArtifact{Path: path}
		header = ArtifactHeader(output.Artifact)
	}
	if len(header) > limit {
		err := fmt.Errorf("output budget %d cannot hold a complete result reference", limit)
		if created {
			err = errors.Join(err, os.Remove(output.Artifact.Path))
		}
		return ToolOutput{}, err
	}
	output.Text = LimitOutput(output.Text, limit-len(header))
	output.Process.OutputComplete = false
	return output, nil
}

// CheckArtifact enforces actor ownership before granting or restoring a reference.
func (s *OutputStore) CheckArtifact(artifact protocol.ToolOutputArtifact) error {
	_, err := s.artifactInfo(artifact.Path)
	return err
}

func (s *OutputStore) artifactInfo(path string) (os.FileInfo, error) {
	dir, err := s.Directory()
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || filepath.Dir(path) != dir || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("tool output artifact does not belong to this actor or is unavailable")
	}
	return info, nil
}

// AuthorizeDelivery checks the selected artifact once before publishing it.
// A rejected preview owns only a file it created, never the input artifact
// or another writer's replacement at the same name.
func (s *OutputStore) AuthorizeDelivery(original, selected protocol.ToolOutputArtifact, allow func(string) error) error {
	if selected.Path == "" {
		return nil
	}
	info, err := s.artifactInfo(selected.Path)
	if err != nil || allow == nil {
		return err
	}
	err = allow(selected.Path)
	if err != nil && original.Path == "" {
		return errors.Join(err, cleanup.RemoveSameFile(selected.Path, info))
	}
	return err
}

// DeferredOutput is a complete status even when no content budget remains.
const DeferredOutput = "[Tool result deferred: insufficient context budget. Run /compact or start a new session before continuing.]"
const DeferredOutputSource = "tool_output_deferred"

func ArtifactHeader(artifact protocol.ToolOutputArtifact) string {
	if artifact.SavedRecord && !artifact.Incomplete {
		return fmt.Sprintf("[Saved record: %s]\n", artifact.Path)
	}
	if artifact.FullDiff && !artifact.Incomplete {
		return fmt.Sprintf("[Full diff: %s]\n", artifact.Path)
	}
	return OutputReferenceHeader(artifact.Path, !artifact.Incomplete)
}

func OutputReferenceHeader(path string, complete bool) string {
	if !complete {
		return fmt.Sprintf("[Tool output truncated. Saved prefix: %s. Read in smaller ranges.]\n", path)
	}
	return fmt.Sprintf("[Tool output truncated. Full result: %s. Search this file with grep or read line ranges before rerunning.]\n", path)
}

func (s *OutputStore) createOutput() (*os.File, error) {
	dir, err := s.Directory()
	if err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "result-*.txt")
}

type outputStoreKey struct{}

func WithOutputStore(ctx context.Context, store *OutputStore) context.Context {
	return context.WithValue(ctx, outputStoreKey{}, store)
}

func OutputStoreFromContext(ctx context.Context) *OutputStore {
	store, _ := ctx.Value(outputStoreKey{}).(*OutputStore)
	return store
}
