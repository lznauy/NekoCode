package session

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
)

// Rename changes only display metadata; IDs, timestamps and history stay intact.
// An empty name clears the custom label.
func (m *Manager) Rename(id, name string) error {
	if err := fs.ValidateSessionID(id); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("会话名称最多 80 个字符，且不能包含控制字符")
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	unlock, err := lockSession(id)
	if err != nil {
		return err
	}
	defer unlock()
	sessions, err := os.OpenRoot(dir())
	if err != nil {
		return err
	}
	defer cleanup.Close(sessions)
	info, err := sessions.Lstat(id)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid session directory: %s", id)
	}
	root, err := sessions.OpenRoot(id)
	if err != nil {
		return err
	}
	defer cleanup.Close(root)

	const manifest = "session.json"
	info, err = root.Lstat(manifest)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("invalid session manifest: %s", id)
	}
	data, err := readSessionFile(root, manifest)
	if err != nil {
		return err
	}
	stored, err := decodeManifest(data, id)
	if err != nil {
		return err
	}
	if _, _, err := readMessageSlot(root, "", stored.Messages); err != nil {
		return err
	}
	previous := stored.header()
	stored.Name = name
	data, err = json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	committed, err := commitManifest(root, previous, stored.header(), data)
	if committed {
		m.mu.Lock()
		if m.sess != nil && m.sess.ID == id {
			m.sess.Name = name
		}
		m.mu.Unlock()
	}
	return err
}
