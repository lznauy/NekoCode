// Package composeconfig defines Compose role settings without loading the JavaScript engine.
package composeconfig

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	DefaultCalls = 12
	MaxCalls     = 48
)

// Script is a named function body supplied by the selected role.
type Script struct {
	RequiresText string `yaml:"requires_text" json:",omitempty"`
	InputPattern string `yaml:"input_pattern" json:",omitempty"`
	Description  string `yaml:"description"`
	Code         string `yaml:"code"`
}

func Validate(scripts map[string]Script, validName func(string) bool) error {
	if len(scripts) > 8 {
		return fmt.Errorf("compose_scripts supports up to 8 scripts")
	}
	for name, script := range scripts {
		switch {
		case !validName(name) || len(name) > 64:
			return fmt.Errorf("invalid compose_scripts name %q (expected a role-style name up to 64 bytes)", name)
		case strings.TrimSpace(script.Description) == "" || len(script.Description) > 256 || strings.ContainsAny(script.Description, "\r\n"):
			return fmt.Errorf("compose_scripts.%s requires a single-line description up to 256 bytes", name)
		case script.RequiresText != "" && (len(script.RequiresText) > 256 || strings.TrimSpace(script.RequiresText) == "" || strings.ContainsAny(script.RequiresText, "\r\n\x00")):
			return fmt.Errorf("compose_scripts.%s requires_text must be a single phrase up to 256 bytes", name)
		case len(script.InputPattern) > 256 || strings.ContainsAny(script.InputPattern, "\r\n\x00"):
			return fmt.Errorf("compose_scripts.%s input_pattern must be one line up to 256 bytes", name)
		case strings.TrimSpace(script.Code) == "" || len(script.Code) > 8192 || strings.ContainsRune(script.Code, 0):
			return fmt.Errorf("compose_scripts.%s requires a JavaScript body up to 8192 bytes without NUL", name)
		}
		if script.InputPattern != "" {
			if _, err := regexp.Compile(script.InputPattern); err != nil {
				return fmt.Errorf("compose_scripts.%s input_pattern: %w", name, err)
			}
		}
	}
	return nil
}

// CheckInput enforces role constraints even for calls that bypass schema validation.
func (script Script) CheckInput(input string, valid bool, contains func(string) bool) error {
	if script.RequiresText != "" && (contains == nil || !contains(script.RequiresText)) {
		return fmt.Errorf("script does not match the latest request; use code for the requested rules")
	}
	if script.InputPattern != "" {
		pattern, err := regexp.Compile(script.InputPattern)
		if err != nil {
			return fmt.Errorf("invalid script input_pattern: %w", err)
		}
		// An earlier short alternative must not hide a full match.
		pattern.Longest()
		match := pattern.FindStringIndex(input)
		if !valid || match == nil || match[0] != 0 || match[1] != len(input) {
			return fmt.Errorf("script requires input matching %q", script.InputPattern)
		}
	}
	return nil
}
