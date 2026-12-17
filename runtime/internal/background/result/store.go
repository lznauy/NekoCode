package result

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
)

// Store uses the directory containing the session state file. An empty state
// path selects an in-memory store with the same immutable-attempt contract.
type Store struct {
	mu      sync.Mutex
	records map[memoryKey][]byte
}

type memoryKey struct {
	session string
	attemptKey
}

func taskDir(statePath, taskKey string) string {
	return filepath.Join(filepath.Dir(statePath), "background-results", taskKey)
}

func (s *Store) Write(statePath string, r Record) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	if len(data) > maxRecordBytes {
		return "", fmt.Errorf("background result exceeds %d bytes", maxRecordBytes)
	}
	key := keyFor(r.TaskID, r.AttemptID)
	if statePath != "" {
		err = publish(filepath.Join(taskDir(statePath, key.task), key.attempt+".json"), data)
		if err != nil {
			return "", err
		}
	} else {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.records == nil {
			s.records = make(map[memoryKey][]byte)
		}
		id := memoryKey{r.SessionID, key}
		if existing := s.records[id]; existing != nil && !bytes.Equal(existing, data) {
			return "", fmt.Errorf("attempt result is already committed")
		}
		s.records[id] = data
	}
	return key.reference(digestOf(data)), nil
}

func publish(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".result-*")
	if err != nil {
		return err
	}
	defer cleanup.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	// Link publishes the finished record without overwriting an existing attempt.
	if err == nil {
		err = os.Link(file.Name(), path)
	}
	if errors.Is(err, os.ErrExist) {
		existing, readErr := readFile(path)
		if readErr != nil {
			return readErr
		}
		if !bytes.Equal(existing, data) {
			return fmt.Errorf("attempt result is already committed")
		}
		err = nil
	}
	return err
}

func (s *Store) Read(statePath, session string, query protocol.ResultQuery) (Record, string, error) {
	key, digest, err := resolveKey(query.ID, query.AttemptID, query.Ref)
	if err != nil {
		return Record{}, "", err
	}
	var data []byte
	if statePath != "" {
		data, err = readFile(filepath.Join(taskDir(statePath, key.task), key.attempt+".json"))
		if err != nil {
			if query.Ref == "" && errors.Is(err, os.ErrNotExist) {
				return Record{}, "", protocol.ErrBackgroundResultNotFound
			}
			return Record{}, "", err
		}
	} else {
		s.mu.Lock()
		data = s.records[memoryKey{session, key}]
		s.mu.Unlock()
		if data == nil {
			if query.Ref == "" {
				return Record{}, "", protocol.ErrBackgroundResultNotFound
			}
			return Record{}, "", os.ErrNotExist
		}
	}
	record, actual, err := decode(data, session, key, digest)
	if err != nil {
		return Record{}, "", err
	}
	return record, key.reference(actual), nil
}

func (s *Store) Delete(statePath, session, task string) error {
	taskKey := digestOf([]byte(task))
	if statePath != "" {
		return os.RemoveAll(taskDir(statePath, taskKey))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.records {
		if id.session == session && id.task == taskKey {
			delete(s.records, id)
		}
	}
	return nil
}

func readFile(path string) ([]byte, error) {
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(file)
	return io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
}
