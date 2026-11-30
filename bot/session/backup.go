package session

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
)

// BackupCurrent copies the durable pre-compaction snapshot without replacing
// any prior backup. The transcript is append-only and shared by every backup.
func (m *Manager) BackupCurrent(compactionID string) (string, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	id := m.CurrentID()
	if err := validateID(id); err != nil {
		return "", err
	}
	if err := validateID(compactionID); err != nil {
		return "", fmt.Errorf("invalid compaction id: %w", err)
	}
	unlock, err := lockSession(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	source := filepath.Join(dir(), id, "session.json")
	data, err := os.ReadFile(source)
	if err != nil {
		return "", err
	}
	stored, err := decodeManifest(data, id)
	if err != nil {
		return "", err
	}
	ref := stored.Messages
	_, messages, err := readMessageSlot(os.DirFS(filepath.Dir(source)), ref)
	if err != nil {
		return "", err
	}
	backupDir := filepath.Join(filepath.Dir(source), "backups")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(backupDir, ".pending-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := writeAtomic(messagesPath(stage, ref.Slot), messages, 0600); err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(stage, "session.json"), data, 0600); err != nil {
		return "", err
	}
	target := filepath.Join(backupDir, "pre-compact-"+compactionID+"-"+rand.Text())
	if err := os.Rename(stage, target); err != nil {
		return "", err
	}
	if err := syncDir(backupDir); err != nil {
		return "", err
	}
	return filepath.Join(target, "session.json"), nil
}
