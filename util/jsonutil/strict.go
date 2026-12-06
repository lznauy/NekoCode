// Package jsonutil decodes JSON contracts without silently overwriting duplicate keys.
package jsonutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

const MaxDepth = 64

// Decode rejects duplicate keys, unknown struct fields and multiple JSON values.
// A nil keyIdentity compares keys exactly.
func Decode(data []byte, dst any, keyIdentity func(string) string) error {
	if err := Validate(data, keyIdentity); err != nil {
		return err
	}
	decode := json.NewDecoder(bytes.NewReader(data))
	decode.DisallowUnknownFields()
	return decode.Decode(dst)
}

// Validate checks a single JSON value for duplicate keys and excessive nesting.
func Validate(data []byte, keyIdentity func(string) string) error {
	scan := json.NewDecoder(bytes.NewReader(data))
	scan.UseNumber()
	if err := scanJSON(scan, 0, keyIdentity); err != nil {
		return err
	}
	if _, err := scan.Token(); err != io.EOF {
		return fmt.Errorf("expected a single JSON value")
	}
	return nil
}

func scanJSON(d *json.Decoder, depth int, keyIdentity func(string) string) error {
	if depth > MaxDepth {
		return fmt.Errorf("JSON exceeds %d nesting levels", MaxDepth)
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			token, err := d.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok {
				return fmt.Errorf("expected object key")
			}
			if keyIdentity != nil {
				key = keyIdentity(key)
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = true
			if err := scanJSON(d, depth+1, keyIdentity); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := scanJSON(d, depth+1, keyIdentity); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	_, err = d.Token()
	return err
}
