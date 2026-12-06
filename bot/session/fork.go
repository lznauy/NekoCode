package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nekocode/bot/policy/ledger"
	"nekocode/bot/provider/types"
	"nekocode/util/attachment"
	"nekocode/util/fs"
)

// Fork persists an independent copy without changing the active identity.
// It reads the committed source and activates neither session.
func (m *Manager) Fork(ctx context.Context, id string) (_ *Snapshot, runErr error) {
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
	id := source.ID
	if source.Subagent != nil {
		return nil, fmt.Errorf("cannot fork a delegated task as a main session")
	}
	if len(source.Messages) == 0 && len(source.Transcript) == 0 {
		return nil, fmt.Errorf("cannot fork an empty conversation")
	}
	identity := newSnapshot(source.CWD)
	target := filepath.Join(dir(), identity.ID)
	if err := os.MkdirAll(dir(), 0700); err != nil {
		return nil, err
	}
	// Reserve the destination, never overwrite an existing session on collision.
	if err := os.Mkdir(target, 0700); err != nil {
		return nil, err
	}
	imageDir, err := attachment.ImageDir(identity.ID)
	if err != nil {
		os.RemoveAll(target)
		return nil, err
	}
	// Reserve image ownership too, including for a text-only branch. Do not
	// adopt an orphan directory or follow an existing destination symlink.
	if err = os.MkdirAll(filepath.Dir(imageDir), 0700); err != nil {
		os.RemoveAll(target)
		return nil, err
	}
	if err = os.Mkdir(imageDir, 0700); err != nil {
		os.RemoveAll(target)
		return nil, err
	}
	defer func() {
		if runErr != nil {
			runErr = errors.Join(runErr, os.RemoveAll(target), os.RemoveAll(imageDir))
		}
	}()
	// The caller supplies an independently owned snapshot. Reuse it instead of
	// cloning every history message and nested slice a second time.
	fork := source
	fork.revision = ""
	fork.Goal = nil
	fork.ID, fork.CreatedAt, fork.UpdatedAt = identity.ID, identity.CreatedAt, identity.UpdatedAt
	fork.ForkedFrom = id
	fork.ForkedAtSeq = len(source.Transcript)
	fork.history = nil
	fork.TranscriptSeq = 0
	fork.CommittedTranscriptSeq = 0
	fork.TranscriptBase = 0
	fork.TranscriptLazy = false
	fork.CheckpointTurns = nil
	fork.CheckpointNext = 0
	fork.Ledger = ledger.Snapshot{}
	fork.PromptTokens = 0
	fork.CompletionTokens = 0
	// Keep both parts of the working-context estimate across the fork.
	// Only cumulative usage starts over.
	fork.CacheHitTokens = 0
	fork.CacheMissTokens = 0
	fork.SubCount = 0
	fork.SubTokens = 0
	fork.SubCacheHit = 0
	fork.SubCacheMiss = 0
	fork.PrefixTurn = nil
	fork.PrefixSystemHash = ""
	fork.PrefixToolsHash = ""
	oldRoles := filepath.Join(dir(), id, "role-results")
	newRoles := filepath.Join(target, "role-results")
	oldImages, err := attachment.ImageDir(id)
	if err != nil {
		return nil, err
	}
	copied := map[string]string{}
	copyPath := func(path string) (string, error) {
		if replacement, ok := copied[path]; ok {
			return replacement, nil
		}
		for _, pair := range [][2]string{{oldRoles, newRoles}, {oldImages, imageDir}} {
			rel, err := filepath.Rel(pair[0], path)
			if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			replacement := filepath.Join(pair[1], rel)
			// Distinct spellings can resolve to the same relative destination.
			// Retain each spelling for the later rewrite of message text.
			canonical := filepath.Join(pair[0], rel)
			if existing, ok := copied[canonical]; ok {
				copied[path] = existing
				return existing, nil
			}
			if err = copyForkFile(ctx, pair[0], pair[1], rel); err != nil {
				return "", fmt.Errorf("copy session attachment %s: %w", path, err)
			}
			copied[canonical], copied[path] = replacement, replacement
			return replacement, nil
		}
		// Workspace/externally owned references retain their ordinary lifecycle.
		return path, nil
	}
	for _, messages := range [][]types.Message{fork.Messages, fork.Transcript} {
		for i := range messages {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if path := messages[i].ToolOutput.Path; path != "" {
				replacement, err := copyPath(path)
				if err != nil {
					return nil, err
				}
				messages[i].ToolOutput.Path = replacement
			}
			for j, path := range messages[i].ToolImagePaths {
				replacement, err := copyPath(path)
				if err != nil {
					return nil, err
				}
				messages[i].ToolImagePaths[j] = replacement
			}
			for j := range messages[i].Images {
				replacement, err := copyPath(messages[i].Images[j].Path)
				if err != nil {
					return nil, err
				}
				messages[i].Images[j].Path = replacement
			}
		}
	}
	// Rendered output references and image envelopes must agree with metadata.
	replacements := make([]string, 0, len(copied)*4)
	textPaths := make(map[string]string, len(copied)*2)
	for old, target := range copied {
		textPaths[old] = target
		// Image envelopes contain JSON-escaped paths on Windows.
		oldJSON, _ := json.Marshal(old)
		targetJSON, _ := json.Marshal(target)
		textPaths[string(oldJSON)] = string(targetJSON)
	}
	keys := make([]string, 0, len(textPaths))
	for old := range textPaths {
		keys = append(keys, old)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	var byFirstByte [256][]string
	for _, old := range keys {
		byFirstByte[old[0]] = append(byFirstByte[old[0]], old)
		replacements = append(replacements, old, textPaths[old])
	}
	if len(replacements) > 0 {
		r := strings.NewReplacer(replacements...)
		fork.Archive = r.Replace(fork.Archive)
		fork.Memory = r.Replace(fork.Memory)
		fork.Skills = r.Replace(fork.Skills)
		for _, messages := range [][]types.Message{fork.Messages, fork.Transcript} {
			for i := range messages {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				msg := &messages[i]
				if len(msg.ReplayBlocks) == 0 {
					msg.Content = r.Replace(msg.Content)
				} else {
					rewriteForkReplay(msg, &byFirstByte, textPaths)
				}
				msg.DeferredContent = r.Replace(msg.DeferredContent)
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = fork.save(); err != nil {
		return nil, err
	}
	return fork, nil
}

// Rewrite text and its replay boundaries together. A path spanning multiple
// text slots belongs to the slot containing its first byte.
func rewriteForkReplay(msg *types.Message, keys *[256][]string, paths map[string]string) {
	text := msg.Content
	nextMatch := func(start int) (int, string) {
		for i := start; i < len(text); i++ {
			for _, key := range keys[text[i]] {
				if strings.HasPrefix(text[i:], key) {
					return i, key
				}
			}
		}
		return len(text), ""
	}
	pos, key := nextMatch(0)
	if key == "" {
		return
	}
	var out strings.Builder
	cursor := 0
	writeThrough := func(end int) int {
		before := out.Len()
		for pos < end {
			out.WriteString(text[cursor:pos])
			out.WriteString(paths[key])
			cursor = pos + len(key)
			pos, key = nextMatch(cursor)
		}
		if cursor < end {
			out.WriteString(text[cursor:end])
			cursor = end
		}
		return out.Len() - before
	}
	blocks := slices.Clone(msg.ReplayBlocks)
	remaining := text
	for i, slot := range blocks {
		if slot.Type == "text" {
			_, remaining = slot.SplitText(remaining)
			blocks[i].TextBytes = writeThrough(len(text) - len(remaining))
		}
	}
	writeThrough(len(text))
	msg.Content, msg.ReplayBlocks = out.String(), blocks
}

// os.Root prevents stored references from escaping their owning directory,
// including through symlink components. Only regular files are copied.
func copyForkFile(ctx context.Context, source, target, rel string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := fs.OpenRegularFileAt(root, rel)
	if err != nil {
		return err
	}
	defer file.Close()
	if err = os.MkdirAll(filepath.Join(target, filepath.Dir(rel)), 0700); err != nil {
		return err
	}
	destination, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer destination.Close()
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
