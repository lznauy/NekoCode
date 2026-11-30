package checkpoint

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nekocode/util/fs"
)

const (
	manifestName      = "manifest.json"
	rewindJournalName = "rewind.json"
)

// fileVersion describes the on-disk result while the tool still owns its path.
type fileVersion struct {
	Digest string `json:"sha256,omitempty"` // empty for absence
	Mode   uint32 `json:"mode,omitempty"`
}

// directoryAnchor binds a missing directory to its closest surviving ancestor.
type directoryAnchor struct {
	Path   string `json:"path"`
	Object string `json:"object"`
}

const directoryModeBits = os.ModePerm | os.ModeSticky | os.ModeSetgid | os.ModeSetuid

type removedDirectory struct {
	directoryAnchor
	Mode uint32 `json:"mode"`
}

type entry struct {
	Path               string             `json:"path"`
	Parent             string             `json:"resolved_parent,omitempty"`
	BeforeParentObject string             `json:"before_parent_object,omitempty"`
	ParentObject       string             `json:"parent_object,omitempty"`
	BeforeAncestor     directoryAnchor    `json:"before_ancestor,omitzero"`
	Ancestor           directoryAnchor    `json:"ancestor,omitzero"`
	RemovedParents     []removedDirectory `json:"removed_parents,omitempty"`
	Before             string             `json:"before"`           // absent | file
	Change             ChangeKind         `json:"change,omitempty"` // created | modified | deleted
	Snapshot           string             `json:"snapshot,omitempty"`
	Digest             string             `json:"snapshot_sha256,omitempty"`
	Mode               uint32             `json:"mode,omitempty"`
	After              *fileVersion       `json:"after,omitempty"`
	Interleaved        bool               `json:"interleaved,omitempty"`
}

type manifest struct {
	Version     int       `json:"version,omitempty"`
	Session     string    `json:"session,omitempty"`
	Turn        string    `json:"turn"`
	UserMessage string    `json:"user_message,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Entries     []entry   `json:"entries"`
	MAC         string    `json:"mac,omitempty"`
}

type rewindRollback struct {
	Path     string `json:"path"`
	Exists   bool   `json:"exists"`
	Snapshot string `json:"snapshot,omitempty"`
	Digest   string `json:"snapshot_sha256,omitempty"`
	Mode     uint32 `json:"mode,omitempty"`
}

type rewindJournal struct {
	ID             string            `json:"id"`
	Session        string            `json:"session"`
	Phase          string            `json:"phase"`
	Target         string            `json:"target"`
	Message        string            `json:"message,omitempty"`
	Turns          []string          `json:"turns"`
	Files          []rewindRollback  `json:"files"`
	Changes        []RollbackChange  `json:"changes"`
	MAC            string            `json:"mac,omitempty"`
	CreatedParents map[string]string `json:"created_parents,omitempty"`
	ParentBases    map[string]string `json:"parent_bases,omitempty"`
}

func snapshotName(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:16]) + ".bin"
}

func (m *Manager) writeManifest(dir string, value manifest) error {
	key, err := m.authKey()
	if err != nil {
		return err
	}
	value.Version = 2
	mac, err := value.signature(key)
	if err != nil {
		return err
	}
	value.MAC = mac
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := fs.WritePrivateAtomic(filepath.Join(dir, manifestName), data); err != nil {
		return err
	}
	return syncPath(dir)
}

func (m *Manager) readManifest(dir string) (manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return manifest{}, fmt.Errorf("checkpoint: read manifest %s: %w", dir, err)
	}
	var value manifest
	if err := json.Unmarshal(data, &value); err != nil {
		return manifest{}, fmt.Errorf("checkpoint: decode manifest %s: %w", dir, err)
	}
	if value.Version != 2 {
		return manifest{}, fmt.Errorf("checkpoint: unsupported manifest version %d in %s; version 2 is required", value.Version, dir)
	}
	key, err := m.authKey()
	if err != nil {
		return manifest{}, err
	}
	provided := value.MAC
	if provided == "" {
		return manifest{}, fmt.Errorf("checkpoint: manifest authentication failed for %s", dir)
	}
	expected, err := value.signature(key)
	if err != nil {
		return manifest{}, err
	}
	if !hmac.Equal([]byte(provided), []byte(expected)) {
		return manifest{}, fmt.Errorf("checkpoint: manifest authentication failed for %s", dir)
	}
	return value, nil
}

func (m *Manager) writeRewindJournal(dir string, value rewindJournal) error {
	key, err := m.authKey()
	if err != nil {
		return err
	}
	value.MAC, err = value.signature(key)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("checkpoint: encode rewind journal: %w", err)
	}
	tmp := filepath.Join(dir, ".rewind.tmp")
	if err := writePrivateFile(tmp, data); err != nil {
		return fmt.Errorf("checkpoint: write rewind journal: %w", err)
	}
	path := filepath.Join(dir, rewindJournalName)
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("checkpoint: commit rewind journal: %w", err)
	}
	if err := syncPath(path); err != nil {
		return fmt.Errorf("checkpoint: sync rewind journal: %w", err)
	}
	if err := syncPath(dir); err != nil {
		return fmt.Errorf("checkpoint: sync rewind directory: %w", err)
	}
	return nil
}

func (m *Manager) readRewindJournal(dir string) (rewindJournal, error) {
	data, err := os.ReadFile(filepath.Join(dir, rewindJournalName))
	if err != nil {
		return rewindJournal{}, fmt.Errorf("checkpoint: read rewind journal %s: %w", dir, err)
	}
	var value rewindJournal
	if err := json.Unmarshal(data, &value); err != nil {
		return rewindJournal{}, fmt.Errorf("checkpoint: decode rewind journal %s: %w", dir, err)
	}
	key, err := m.authKey()
	if err != nil {
		return rewindJournal{}, err
	}
	provided := value.MAC
	expected, err := value.signature(key)
	if err != nil {
		return rewindJournal{}, err
	}
	if provided == "" || !hmac.Equal([]byte(provided), []byte(expected)) {
		return rewindJournal{}, fmt.Errorf("checkpoint: rewind journal authentication failed for %s", dir)
	}
	return value, nil
}

func (value manifest) signature(key []byte) (string, error) {
	value.MAC = ""
	return signJSON(key, value)
}

func (value rewindJournal) signature(key []byte) (string, error) {
	value.MAC = ""
	return signJSON(key, value)
}

func signJSON(key []byte, value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func validateRewindJournal(value rewindJournal, session string) error {
	if value.Session != session || !validID(value.Session) {
		return fmt.Errorf("checkpoint: invalid rewind journal session %q", value.Session)
	}
	if !validID(value.ID) {
		return fmt.Errorf("checkpoint: invalid rewind journal id %q", value.ID)
	}
	switch value.Phase {
	case "prepared", "staged", "committed", "acknowledged":
	default:
		return fmt.Errorf("checkpoint: invalid rewind journal phase %q", value.Phase)
	}
	seenTurns := make(map[string]struct{}, len(value.Turns))
	for _, turn := range value.Turns {
		if !validID(turn) {
			return fmt.Errorf("checkpoint: invalid rewind journal turn %q", turn)
		}
		if _, exists := seenTurns[turn]; exists {
			return fmt.Errorf("checkpoint: duplicate rewind journal turn %q", turn)
		}
		seenTurns[turn] = struct{}{}
	}
	if len(value.Turns) == 0 || value.Target != value.Turns[0] {
		return fmt.Errorf("checkpoint: rewind journal target %q does not match consumed turns", value.Target)
	}
	seenPaths := make(map[string]struct{}, len(value.Files))
	validParents := make(map[string]bool)
	for _, item := range value.Files {
		if item.Path == "" || !filepath.IsAbs(item.Path) || filepath.Clean(item.Path) != item.Path {
			return fmt.Errorf("checkpoint: invalid rewind rollback path %q", item.Path)
		}
		if _, exists := seenPaths[item.Path]; exists {
			return fmt.Errorf("checkpoint: duplicate rewind rollback path %s", item.Path)
		}
		seenPaths[item.Path] = struct{}{}
		if len(value.CreatedParents) > 0 && !item.Exists {
			for dir := filepath.Dir(item.Path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
				validParents[dir] = true
			}
		}
		if item.Mode&^0o777 != 0 {
			return fmt.Errorf("checkpoint: invalid rewind rollback mode %#o for %s", item.Mode, item.Path)
		}
		if item.Exists {
			if item.Snapshot != snapshotName(item.Path) || filepath.Base(item.Snapshot) != item.Snapshot {
				return fmt.Errorf("checkpoint: invalid rewind rollback snapshot for %s", item.Path)
			}
			if !validContentDigest(item.Digest) {
				return fmt.Errorf("checkpoint: invalid rewind rollback digest for %s", item.Path)
			}
		} else if item.Snapshot != "" || item.Digest != "" {
			return fmt.Errorf("checkpoint: unexpected rewind rollback snapshot for %s", item.Path)
		}
	}
	for parent, object := range value.CreatedParents {
		if !validParents[parent] || (object == "" && value.Phase != "prepared") {
			return fmt.Errorf("checkpoint: invalid restored directory %q", parent)
		}
		base := filepath.Dir(parent)
		_, nested := value.CreatedParents[base]
		if !nested && value.ParentBases[base] == "" && (value.Phase == "prepared" || value.Phase == "staged") {
			return fmt.Errorf("checkpoint: cannot verify the original directory for %s; review the interrupted rewind manually", parent)
		}
	}
	seenChanges := make(map[string]struct{}, len(value.Changes))
	for _, change := range value.Changes {
		if _, exists := seenPaths[change.Path]; !exists {
			return fmt.Errorf("checkpoint: rewind change path %q has no rollback record", change.Path)
		}
		if _, exists := seenChanges[change.Path]; exists {
			return fmt.Errorf("checkpoint: duplicate rewind change path %s", change.Path)
		}
		seenChanges[change.Path] = struct{}{}
		switch change.Action {
		case RollbackRemovedCreatedFile, RollbackRestoredFile, RollbackRestoredDeletedFile:
		default:
			return fmt.Errorf("checkpoint: invalid rewind action %q for %s", change.Action, change.Path)
		}
	}
	if len(seenChanges) != len(seenPaths) {
		return fmt.Errorf("checkpoint: rewind journal changes do not cover every rollback path")
	}
	return nil
}

func validateManifest(value manifest, expectedSession, expectedTurn string) error {
	if value.Session != expectedSession || !validID(value.Session) {
		return fmt.Errorf("checkpoint: manifest session %q does not match %q", value.Session, expectedSession)
	}
	if value.Turn != expectedTurn || !validID(value.Turn) {
		return fmt.Errorf("checkpoint: manifest turn %q does not match %q", value.Turn, expectedTurn)
	}
	seen := make(map[string]struct{}, len(value.Entries))
	for _, item := range value.Entries {
		if item.Path == "" || !filepath.IsAbs(item.Path) || filepath.Clean(item.Path) != item.Path {
			return fmt.Errorf("checkpoint: invalid manifest path %q", item.Path)
		}
		if _, exists := seen[item.Path]; exists {
			return fmt.Errorf("checkpoint: duplicate manifest path %s", item.Path)
		}
		seen[item.Path] = struct{}{}
		if item.Mode&^0o777 != 0 {
			return fmt.Errorf("checkpoint: invalid mode %#o for %s", item.Mode, item.Path)
		}
		for _, anchor := range []directoryAnchor{item.Ancestor, item.BeforeAncestor} {
			if anchor != (directoryAnchor{}) {
				rel, err := filepath.Rel(anchor.Path, item.Parent)
				if err != nil || anchor.Object == "" || !filepath.IsAbs(anchor.Path) || !filepath.IsLocal(rel) || rel == "." {
					return fmt.Errorf("checkpoint: invalid directory ancestor for %s", item.Path)
				}
			}
		}
		if len(item.RemovedParents) > 0 {
			dir := item.Parent
			for _, removed := range item.RemovedParents {
				if removed.Path != dir || removed.Object == "" || os.FileMode(removed.Mode)&^directoryModeBits != 0 || dir == filepath.Dir(dir) {
					return fmt.Errorf("checkpoint: invalid removed directory for %s", item.Path)
				}
				dir = filepath.Dir(dir)
			}
			if item.ParentObject != "" || dir != item.Ancestor.Path {
				return fmt.Errorf("checkpoint: inconsistent removed directories for %s", item.Path)
			}
		}
		if v := item.After; v != nil {
			if v.Mode&^0o777 != 0 || (v.Digest == "" && v.Mode != 0) || (v.Digest != "" && !validContentDigest(v.Digest)) {
				return fmt.Errorf("checkpoint: invalid written version for %s", item.Path)
			}
		}
		switch item.Change {
		case ChangeCreated, ChangeModified, ChangeDeleted:
		default:
			return fmt.Errorf("checkpoint: invalid change %q for %s", item.Change, item.Path)
		}
		switch item.Before {
		case "absent":
			if item.Snapshot != "" || item.Digest != "" || item.Change != ChangeCreated {
				return fmt.Errorf("checkpoint: invalid absent state for %s", item.Path)
			}
		case "file":
			if item.Snapshot != snapshotName(item.Path) || filepath.Base(item.Snapshot) != item.Snapshot {
				return fmt.Errorf("checkpoint: invalid snapshot for %s", item.Path)
			}
			if !validContentDigest(item.Digest) {
				return fmt.Errorf("checkpoint: invalid snapshot digest for %s", item.Path)
			}
			if item.Change != ChangeModified && item.Change != ChangeDeleted {
				return fmt.Errorf("checkpoint: invalid file change %q for %s", item.Change, item.Path)
			}
		default:
			return fmt.Errorf("checkpoint: invalid state %q for %s", item.Before, item.Path)
		}
	}
	return nil
}

func validContentDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}
