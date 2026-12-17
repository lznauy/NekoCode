package session

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/protocol"
)

var ErrForegroundBusy = protocol.ErrSessionWriteBusy

type writeLeaseKey struct{}

type writeLease struct {
	manager *Manager
	id      string
	mu      sync.Mutex
	file    *os.File
	users   int
}

func (l *writeLease) retain() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.users == 0 {
		return false
	}
	l.users++
	return true
}

func (l *writeLease) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users--
	if l.users == 0 {
		_ = l.file.Close()
	}
}

// BeginForeground admits an independent turn against the current snapshot.
func (m *Manager) BeginForeground(ctx context.Context) (func(), error) {
	_, release, err := m.BeginWrite(ctx, m.CurrentID())
	return release, err
}

// BeginWrite excludes writers of id across processes. The returned context
// lets a command and its continuation share the same lease. When id is the
// active snapshot, admission also rejects stale contents before any work.
// ID-addressed operations on an inactive session use its latest disk state.
func (m *Manager) BeginWrite(ctx context.Context, id string) (context.Context, func(), error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return ctx, nil, err
	}
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if held, _ := ctx.Value(writeLeaseKey{}).(*writeLease); held != nil && held.manager == m && held.id == id && held.retain() {
		return ctx, sync.OnceFunc(held.release), nil
	}
	lockDir := fs.NekocodeDataDir("locks")
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return ctx, nil, err
	}
	root, err := os.OpenRoot(lockDir)
	if err != nil {
		return ctx, nil, err
	}
	defer cleanup.Close(root)
	key := sha256.Sum256([]byte(strings.ToLower(id)))
	f, err := filelock.OpenInRoot(root, fmt.Sprintf("turn-%x.lock", key))
	if err != nil {
		return ctx, nil, err
	}
	locked, err := filelock.TryLock(f)
	if !locked || err != nil {
		_ = f.Close()
		if err != nil {
			return ctx, nil, err
		}
		return ctx, nil, fmt.Errorf("%w: %s", ErrForegroundBusy, id)
	}
	m.mu.Lock()
	var current *Snapshot
	if s := m.sess; s != nil && s.ID == id {
		current = &Snapshot{ID: s.ID, revision: s.revision, TranscriptSeq: s.TranscriptSeq}
	}
	m.mu.Unlock()
	if current != nil {
		if err := current.checkWriteBase(ctx); err != nil {
			_ = f.Close()
			return ctx, nil, err
		}
	}
	lease := &writeLease{manager: m, id: id, file: f, users: 1}
	return context.WithValue(ctx, writeLeaseKey{}, lease), sync.OnceFunc(lease.release), nil
}

func (s *Snapshot) checkWriteBase(ctx context.Context) error {
	unlock, err := lockSessionContext(ctx, s.ID)
	if err != nil {
		return err
	}
	defer unlock()
	directory := filepath.Join(dir(), s.ID)
	if _, _, err := s.readBase(filepath.Join(directory, "session.json")); err != nil {
		return err
	}
	// Even a new draft may have a journal left by an interrupted first commit.
	count, err := newHistoryStore(directory).countContext(ctx, s.TranscriptSeq, false)
	if err == nil && count != s.TranscriptSeq {
		return fmt.Errorf("%w: reload the recovered transcript before continuing", ErrSessionConflict)
	}
	return err
}
