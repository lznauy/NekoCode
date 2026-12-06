// Package backgroundresult stores immutable task-attempt records independently of scheduler state.
package backgroundresult

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"nekocode/protocol"
)

const refPrefix = "background-result.v1."
const maxRecordBytes = 8 << 20

// One immutable record per task attempt. Mutable scheduling state contains only
// a reference and delivery projection; notification limits never discard evidence.
type Record struct {
	Owner      protocol.RoleIdentity     `json:"owner,omitzero"`
	SessionID  string                    `json:"session_id"`
	TaskID     string                    `json:"task_id"`
	AttemptID  string                    `json:"attempt_id"`
	AttemptSeq int                       `json:"attempt_seq,omitempty"`
	Error      string                    `json:"error,omitempty"`
	Status     string                    `json:"status"`
	Isolation  string                    `json:"isolation,omitempty"`
	Result     protocol.BackgroundResult `json:"result"`
}

func (record Record) Text() string {
	result := record.Result
	if result.Review == nil {
		return result.Text
	}
	data, _ := json.Marshal(result.Review)
	return string(data)
}

func digestOf(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

type attemptKey struct{ task, attempt string }

func keyFor(task, attempt string) attemptKey {
	return attemptKey{digestOf([]byte(task)), digestOf([]byte(attempt))}
}

func (k attemptKey) reference(digest string) string {
	return refPrefix + k.task + "." + k.attempt + "." + digest
}

func resolveKey(task, attempt, ref string) (attemptKey, string, error) {
	if ref == "" {
		if task == "" || attempt == "" {
			return attemptKey{}, "", protocol.ErrBackgroundResultNotFound
		}
		return keyFor(task, attempt), "", nil
	}
	suffix, ok := strings.CutPrefix(ref, refPrefix)
	if !ok {
		return attemptKey{}, "", protocol.ErrBackgroundResultNotFound
	}
	parts := strings.SplitN(suffix, ".", 4)
	if len(parts) != 3 {
		return attemptKey{}, "", fmt.Errorf("invalid background result reference")
	}
	for _, part := range parts {
		decoded, err := hex.DecodeString(part)
		if err != nil || len(decoded) != sha256.Size {
			return attemptKey{}, "", fmt.Errorf("invalid background result reference")
		}
	}
	return attemptKey{parts[0], parts[1]}, parts[2], nil
}

func decode(data []byte, session string, key attemptKey, expectedDigest string) (Record, string, error) {
	var record Record
	if len(data) > maxRecordBytes {
		return record, "", fmt.Errorf("background result exceeds size limit")
	}
	digest := digestOf(data)
	if expectedDigest != "" && expectedDigest != digest {
		return record, "", fmt.Errorf("background result content changed")
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, "", err
	}
	if err := record.validate(); err != nil {
		return record, "", err
	}
	if record.SessionID != session || keyFor(record.TaskID, record.AttemptID) != key {
		return record, "", fmt.Errorf("result record does not match this parent/task/attempt")
	}
	return record, digest, nil
}

func (record Record) validate() error {
	// JSON replaces invalid UTF-8, which would change the identity used by the reference.
	if record.TaskID == "" || record.AttemptID == "" || !utf8.ValidString(record.TaskID) || !utf8.ValidString(record.AttemptID) || !utf8.ValidString(record.SessionID) {
		return fmt.Errorf("invalid background result identity")
	}
	switch record.Status {
	case "completed", "partial", "failed", "interrupted":
	default:
		return fmt.Errorf("result record is not terminal")
	}
	if review := record.Result.Review; review != nil {
		if err := protocol.ValidateHandoff(review.Outcome, review.NextAction, review.Unfinished); err != nil {
			return err
		}
		if record.Status == "completed" && len(review.Unfinished) > 0 {
			return fmt.Errorf("completed result contains unfinished work")
		}
	}
	return nil
}
