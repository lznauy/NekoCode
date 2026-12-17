// Package connect provides the shared building blocks for IM connectors
// (telegram, feishu, QQ, ...): the connect.json file layer, the pairing
// state machine, the connector run-state base, shared text commands, the
// stream throttle, and the event-dispatch loop.
//
// The package offers composable parts, not a base class: each channel keeps
// its own package entry and wires these pieces together.
package connect

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
)

// FileStore reads and writes ~/.nekocode/connect.json one section at a
// time. Sections owned by other connectors are preserved verbatim as raw
// JSON, so concurrent connectors never clobber each other's configuration.
type FileStore struct {
	path string
}

// DefaultFileStore stores at ~/.nekocode/connect.json.
func DefaultFileStore() *FileStore {
	return &FileStore{path: filepath.Join(fs.NekocodeHome(), "connect.json")}
}

// Path returns the underlying file path.
func (s *FileStore) Path() string { return s.path }

func (s *FileStore) readSections() (map[string]json.RawMessage, error) {
	sections, err := fs.ReadJSONFile[map[string]json.RawMessage](s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sections == nil {
		return nil, errors.New("connect.json must contain an object")
	}
	return sections, nil
}

// SectionVersion identifies the observed section, including edits made outside NekoCode.
type SectionVersion struct{ digest [sha256.Size]byte }

var ErrConfigChanged = errors.New("configuration changed; retry the command")

func sectionVersion(raw json.RawMessage) (SectionVersion, error) {
	if raw == nil {
		return SectionVersion{}, nil
	}
	// Match encoding/json's formatting of untouched sections on the next write.
	compact, err := json.Marshal(raw)
	return SectionVersion{digest: sha256.Sum256(compact)}, err
}

// LoadVersioned reads the config and its comparison token from the same file snapshot.
func (s *FileStore) LoadVersioned(section string, out any) (*SectionVersion, error) {
	sections, err := s.readSections()
	if err != nil {
		return nil, err
	}
	dst := reflect.ValueOf(out)
	if dst.Kind() != reflect.Pointer || dst.IsNil() {
		return nil, fmt.Errorf("connector %s config destination must be a non-nil pointer", section)
	}
	// Each section is a complete snapshot, including when it is absent.
	next := reflect.New(dst.Elem().Type())
	raw := sections[section]
	if raw != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("connector %s config must be an object", section)
		}
		var revision string
		if err := json.Unmarshal(fields["_revision"], &revision); err != nil || revision == "" {
			return nil, fmt.Errorf("connector %s config requires a nonempty _revision; reset this channel with /im connect %s reset before configuring it again", section, section)
		}
		delete(fields, "_revision")
		data, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(next.Interface()); err != nil {
			return nil, fmt.Errorf("connector %s config: %w", section, err)
		}
	}
	version, err := sectionVersion(raw)
	if err != nil {
		return nil, err
	}
	dst.Elem().Set(next.Elem())
	return &version, nil
}

// SaveVersioned replaces an object config if expected still matches. A nil expected
// requests an unconditional replacement. Even a reset to identical settings
// invalidates prior snapshots through the revision stored inside this section.
func (s *FileStore) SaveVersioned(section string, v any, expected *SectionVersion) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("connector config must be an object")
	}
	fields["_revision"], err = json.Marshal(rand.Text())
	if err != nil {
		return err
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	unlock, err := filelock.Acquire(s.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	file, err := s.readSections()
	if err != nil {
		return err
	}
	if expected != nil {
		current, err := sectionVersion(file[section])
		if err != nil {
			return err
		}
		if current != *expected {
			return ErrConfigChanged
		}
	}
	if file == nil {
		file = make(map[string]json.RawMessage)
	}
	file[section] = raw
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return fs.WritePrivateAtomic(s.path, append(data, '\n'))
}
