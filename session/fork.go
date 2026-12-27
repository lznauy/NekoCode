package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/internal/attachment"
	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/provider/types"
)

// Fork persists an independent copy without changing the active identity.
// It reads the committed source and activates neither session.
func (m *Manager) Fork(ctx context.Context, id string) (*Snapshot, error) {
	if err := m.persistMu.lockContext(ctx); err != nil {
		return nil, err
	}
	defer m.persistMu.Unlock()
	source, err := loadModeContext(ctx, id, false)
	if err != nil {
		return nil, err
	}
	return forkSnapshot(ctx, source)
}

// ForkCurrent consumes a detached live snapshot. Its working context and any
// pending transcript tail belong to the new branch; the parent stays as saved.
func (m *Manager) ForkCurrent(ctx context.Context, live *Snapshot) (*Snapshot, error) {
	if err := m.persistMu.lockContext(ctx); err != nil {
		return nil, err
	}
	defer m.persistMu.Unlock()
	if live == nil || live.ID == "" || live.ID != m.CurrentID() {
		return nil, fmt.Errorf("fork source is not the current session")
	}
	if live.TranscriptBase > 0 {
		history := make([]types.Message, 0, live.TranscriptBase+len(live.Transcript))
		if err := m.WalkHistoryContext(ctx, live.TranscriptBase, func(msg types.Message) error {
			history = append(history, msg)
			return nil
		}); err != nil {
			return nil, err
		}
		live.Transcript = append(history, live.Transcript...)
	}
	return forkSnapshot(ctx, live)
}

func forkSnapshot(ctx context.Context, source *Snapshot) (_ *Snapshot, runErr error) {
	if source.Subagent != nil {
		return nil, fmt.Errorf("cannot fork a delegated task as a main session")
	}
	if len(source.Messages) == 0 && len(source.Transcript) == 0 {
		return nil, fmt.Errorf("cannot fork an empty conversation")
	}
	if err := checkSnapshotVersion(source.FormatVersion); err != nil {
		return nil, err
	}
	fork := source.forkConversation()
	target := filepath.Join(dir(), fork.ID)
	imageDir, err := attachment.ImageDir(fork.ID)
	if err != nil {
		return nil, err
	}
	// Reserve both directories, even for a text-only branch. Never adopt or
	// clean an existing directory on collision.
	for _, path := range []string{target, imageDir} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return nil, err
		}
		defer func() {
			if runErr != nil {
				runErr = errors.Join(runErr, os.RemoveAll(path))
			}
		}()
	}
	if err := fork.copyAttachments(ctx, target, imageDir); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := fork.save(); err != nil {
		return nil, err
	}
	return fork, nil
}

// A branch inherits the detached conversation and its working-context
// estimate. Usage, active goals, checkpoints and persisted state start fresh.
func (s *Snapshot) forkConversation() *Snapshot {
	f := newSnapshot(s.CWD)
	f.ForkedFrom, f.ForkedAtSeq = s.ID, len(s.Transcript)
	f.Name, f.InteractionMode = s.Name, s.InteractionMode
	f.ContextRole, f.MixedRoles, f.RoleTodos = s.ContextRole, s.MixedRoles, s.RoleTodos
	f.TodoGroup, f.SequentialPlans, f.TodoPlans, f.Todos = s.TodoGroup, s.SequentialPlans, s.TodoPlans, s.Todos
	f.TaskUpdateSequence = s.TaskUpdateSequence
	f.SystemPrompt, f.Skills, f.LoadedSkills = s.SystemPrompt, s.Skills, s.LoadedSkills
	f.Memory, f.Archive, f.CompactionBlob = s.Memory, s.Archive, s.CompactionBlob
	f.UserRequests = append([]string(nil), s.UserRequests...)
	f.Messages, f.Transcript = s.Messages, s.Transcript
	f.ContextWindow, f.TrackerPrompt, f.TrackerNewTokens = s.ContextWindow, s.TrackerPrompt, s.TrackerNewTokens
	f.CompactCount, f.TrimCount = s.CompactCount, s.TrimCount
	return f
}

func (fork *Snapshot) copyAttachments(ctx context.Context, target, imageDir string) error {
	oldRoles := filepath.Join(dir(), fork.ForkedFrom, "role-results")
	newRoles := filepath.Join(target, "role-results")
	oldImages, err := attachment.ImageDir(fork.ForkedFrom)
	if err != nil {
		return err
	}
	copied := make(map[string]string)
	copyPath := func(ref *string) error {
		path := *ref
		if path == "" {
			return nil
		}
		if replacement, ok := copied[path]; ok {
			*ref = replacement
			return nil
		}
		for _, pair := range [][2]string{{oldRoles, newRoles}, {oldImages, imageDir}} {
			rel, err := filepath.Rel(pair[0], path)
			if err != nil || rel == "." || !filepath.IsLocal(rel) {
				continue
			}
			replacement := filepath.Join(pair[1], rel)
			// Distinct spellings can resolve to the same relative destination.
			// Retain each spelling for the later rewrite of message text.
			canonical := filepath.Join(pair[0], rel)
			if existing, ok := copied[canonical]; ok {
				copied[path] = existing
				*ref = existing
				return nil
			}
			if err := copyForkFile(ctx, pair[0], pair[1], rel); err != nil {
				return fmt.Errorf("copy session attachment %s: %w", path, err)
			}
			copied[canonical], copied[path] = replacement, replacement
			*ref = replacement
			return nil
		}
		// Workspace/externally owned references retain their ordinary lifecycle.
		return nil
	}
	for _, messages := range [][]types.Message{fork.Messages, fork.Transcript} {
		for i := range messages {
			if err := ctx.Err(); err != nil {
				return err
			}
			msg := &messages[i]
			if err := copyPath(&msg.ToolOutput.Path); err != nil {
				return err
			}
			for j := range msg.ToolImagePaths {
				if err := copyPath(&msg.ToolImagePaths[j]); err != nil {
					return err
				}
			}
			for j := range msg.Images {
				if err := copyPath(&msg.Images[j].Path); err != nil {
					return err
				}
			}
		}
	}
	if len(copied) == 0 {
		return nil
	}
	return fork.rewriteReferences(ctx, copied)
}

// A reference in an earlier message can be owned by a later attachment.
// Collect paths first, then replace plain and JSON-escaped spellings together.
func (fork *Snapshot) rewriteReferences(ctx context.Context, copied map[string]string) error {
	r := forkPaths{paths: maps.Clone(copied)}
	for old, target := range copied {
		// Keep quotes in their original slots. A literal filename takes
		// precedence if it looks like the escaped spelling of another path.
		escaped, _ := json.Marshal(old)
		key := string(escaped[1 : len(escaped)-1])
		if _, literal := copied[key]; !literal {
			value, _ := json.Marshal(target)
			r.paths[key] = string(value[1 : len(value)-1])
		}
	}
	for key := range r.paths {
		r.lengths[key[0]] = append(r.lengths[key[0]], len(key))
	}
	for i, sizes := range r.lengths {
		slices.Sort(sizes)
		slices.Reverse(sizes)
		r.lengths[i] = slices.Compact(sizes)
	}
	fork.Archive, _ = r.replace(fork.Archive, nil)
	for i := range fork.UserRequests {
		fork.UserRequests[i], _ = r.replace(fork.UserRequests[i], nil)
	}
	fork.Memory, _ = r.replace(fork.Memory, nil)
	fork.Skills, _ = r.replace(fork.Skills, nil)
	for _, messages := range [][]types.Message{fork.Messages, fork.Transcript} {
		for i := range messages {
			if err := ctx.Err(); err != nil {
				return err
			}
			msg := &messages[i]
			msg.Content, msg.ReplayBlocks = r.replace(msg.Content, msg.ReplayBlocks)
			msg.DeferredContent, _ = r.replace(msg.DeferredContent, nil)
		}
	}
	return nil
}

// Most attachment names have the same length. Try each length once,
// longest first, regardless of how many files have that prefix.
type forkPaths struct {
	paths   map[string]string
	lengths [256][]int
}

// A path spanning multiple text slots belongs to its first slot.
func (r *forkPaths) replace(text string, slots []types.ReplayBlock) (string, []types.ReplayBlock) {
	nextMatch := func(start int) (int, string) {
		for i := start; i < len(text); i++ {
			for _, n := range r.lengths[text[i]] {
				if n > len(text)-i {
					continue
				}
				key := text[i : i+n]
				if _, ok := r.paths[key]; ok {
					return i, key
				}
			}
		}
		return len(text), ""
	}
	pos, key := nextMatch(0)
	if key == "" {
		return text, slots
	}
	var out strings.Builder
	out.Grow(len(text) - len(key) + len(r.paths[key]))
	cursor := 0
	writeThrough := func(end int) int {
		before := out.Len()
		for pos < end {
			out.WriteString(text[cursor:pos])
			out.WriteString(r.paths[key])
			cursor = pos + len(key)
			pos, key = nextMatch(cursor)
		}
		if cursor < end {
			out.WriteString(text[cursor:end])
			cursor = end
		}
		return out.Len() - before
	}
	blocks := slices.Clone(slots)
	remaining := text
	for i, slot := range blocks {
		if slot.Type == "text" {
			_, remaining = slot.SplitText(remaining)
			blocks[i].TextBytes = writeThrough(len(text) - len(remaining))
		}
	}
	writeThrough(len(text))
	return out.String(), blocks
}

// os.Root prevents stored references from escaping their owning directory,
// including through symlink components. Only regular files are copied.
func copyForkFile(ctx context.Context, source, target, rel string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer cleanup.Close(root)
	file, err := fs.OpenRegularFileAt(root, rel)
	if err != nil {
		return err
	}
	defer cleanup.Close(file)
	if err = os.MkdirAll(filepath.Join(target, filepath.Dir(rel)), 0700); err != nil {
		return err
	}
	destination, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer cleanup.Close(destination)
	out, err := destination.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, &forkReader{ctx: ctx, reader: file})
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

type forkReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *forkReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
