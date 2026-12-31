package session

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

const maxPreCompactBackups = 3

// BackupCurrent copies the durable pre-compaction snapshot without replacing
// any prior backup, then prunes older pre-compact backups beyond
// maxPreCompactBackups so long-lived sessions do not accumulate unbounded
// snapshots. The transcript is append-only and shared by every backup.
func (m *Manager) BackupCurrent(compactionID string) (string, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	id := m.CurrentID()
	if err := fs.ValidateSessionID(id); err != nil {
		return "", err
	}
	if err := fs.ValidateSessionComponent(compactionID); err != nil {
		return "", fmt.Errorf("invalid compaction id: %w", err)
	}
	unlock, err := lockSession(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	source := filepath.Join(dir(), id, "session.json")
	data, err := readSessionFile(nil, source)
	if err != nil {
		return "", err
	}
	stored, err := decodeManifest(data, id)
	if err != nil {
		return "", err
	}
	ref := stored.Messages
	_, messages, err := readMessageSlot(nil, filepath.Dir(source), ref)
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
	defer cleanup.RemoveAll(stage)
	if err := writeBackupFiles(stage, ref.Slot, messages, data); err != nil {
		return "", err
	}
	suffix := rand.Text()
	target := filepath.Join(backupDir, "pre-compact-"+compactionID+"-"+suffix)
	err = os.Rename(stage, target)
	if errors.Is(err, syscall.ENAMETOOLONG) {
		target = filepath.Join(backupDir, fmt.Sprintf("pre-compact-%x-%s", sha256.Sum256([]byte(compactionID)), suffix))
		err = os.Rename(stage, target)
	}
	if err != nil {
		return "", err
	}
	pruneOldPreCompactBackups(backupDir, target, maxPreCompactBackups)
	if err := fs.SyncDirectory(backupDir); err != nil {
		return "", err
	}
	return filepath.Join(target, "session.json"), nil
}

func pruneOldPreCompactBackups(backupDir, keepPath string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return
	}
	type backupItem struct {
		path string
		mod  time.Time
	}
	var items []backupItem
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "pre-compact-") {
			continue
		}
		path := filepath.Join(backupDir, entry.Name())
		if path == keepPath {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, backupItem{
			path: path,
			mod:  info.ModTime(),
		})
	}
	maxOthers := keep - 1
	if len(items) <= maxOthers {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mod.Equal(items[j].mod) {
			return items[i].path < items[j].path
		}
		return items[i].mod.Before(items[j].mod)
	})
	for _, item := range items[:len(items)-maxOthers] {
		_ = os.RemoveAll(item.path)
	}
}

func writeBackupFiles(stage string, slot int, messages, manifest []byte) error {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer cleanup.Close(root)
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{messagesPath("", slot), messages},
		{"session.json", manifest},
	} {
		file, err := root.OpenFile(entry.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		if err := writeAndSync(file, entry.data, 0600); err != nil {
			return err
		}
	}
	return syncRootDir(root)
}
