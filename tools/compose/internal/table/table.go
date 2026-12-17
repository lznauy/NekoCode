// Package table handles optional TSV records independently of the JS runtime.
package table

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"nekocode/internal/secrets"
)

// Only an exact permutation can be recovered without guessing what a cell means.
// Leave other mismatches to the final validator so they retain its diagnostics.
func OrderColumns(record, header string) (string, error) {
	first, _, _ := strings.Cut(record, "\n")
	source := strings.TrimSuffix(first, "\r")
	if source == header || strings.Count(source, "\t") != strings.Count(header, "\t") {
		return record, nil
	}
	positions := map[string]int{}
	for name := range strings.SplitSeq(source, "\t") {
		if _, duplicate := positions[name]; duplicate {
			return record, nil
		}
		positions[name] = len(positions)
	}
	order := make([]int, 0, len(positions))
	for name := range strings.SplitSeq(header, "\t") {
		index, ok := positions[name]
		if !ok {
			return record, nil
		}
		order = append(order, index)
	}
	// Redact before moving cells as well as in the output store after the move.
	ordered, _, err := scan(secrets.Redact(record), source, order)
	return ordered, err
}

// A header-only table represents an empty result. Allow a final newline and CRLF.
func Validate(record, header string) (int, error) {
	_, rows, err := scan(record, header, nil)
	return rows, err
}

// A nonempty order reuses the validated cells to emit each row. Validation
// alone needs no row buffer. The caller only receives output on success.
func scan(record, header string, order []int) (string, int, error) {
	first, body, _ := strings.Cut(record, "\n")
	line := strings.TrimSuffix(first, "\r")
	width := strings.Count(header, "\t") + 1
	if line != header {
		if strings.Contains(header, `\t`) && !strings.Contains(header, "\t") && strings.Contains(line, "\t") {
			return "", 0, errors.New("record_header contains literal backslash-t. Pass tab characters in the outer argument, matching the TSV header in line 1")
		}
		if strings.Contains(line, `\t`) && !strings.Contains(line, "\t") && strings.Contains(header, "\t") {
			return "", 0, errors.New("record line 1 contains literal backslash-t. Join header and row fields with actual tab characters")
		}
		return "", 0, fmt.Errorf("record line 1 has %d tab-separated fields; match the %d names in record_header in order and put the header before the data rows", strings.Count(line, "\t")+1, width)
	}
	var ordered strings.Builder
	var cells []string
	lineNo := 1
	if len(order) > 0 {
		ordered.Grow(len(record))
		cells = make([]string, width)
		// The source header participates in the same permutation as its rows.
		body, lineNo = record, 0
	}
	for body != "" {
		raw, rest, newline := strings.Cut(body, "\n")
		body = rest
		lineNo++
		line := strings.TrimSuffix(raw, "\r")
		if strings.ContainsAny(line, "\r\x00") || strings.Count(line, "\t")+1 != width {
			return "", 0, fmt.Errorf("record line %d must contain %d tab-separated fields", lineNo, width)
		}
		fields := line
		for col := range width {
			cell, rest, _ := strings.Cut(fields, "\t")
			fields = rest
			if strings.TrimSpace(cell) == "" {
				return "", 0, fmt.Errorf("record line %d column %d is empty", lineNo, col+1)
			}
			if cells != nil {
				cells[col] = cell
			}
		}
		if cells == nil {
			continue
		}
		for i, index := range order {
			if i > 0 {
				ordered.WriteByte('\t')
			}
			ordered.WriteString(cells[index])
		}
		ordered.WriteString(raw[len(line):])
		if newline {
			ordered.WriteByte('\n')
		}
	}
	return ordered.String(), lineNo - 1, nil
}

// Formatter is installed on the tools object only for checked tables.
//
//go:embed formatter.js
var Formatter string

func ValidateHeader(header string, limit int) error {
	if len(header) > limit || strings.ContainsAny(header, "\r\n\x00") {
		return errors.New("record_header must be a single TSV header line within 256 KiB")
	}
	seen := map[string]bool{}
	for column := range strings.SplitSeq(header, "\t") {
		if strings.TrimSpace(column) == "" || seen[column] {
			return errors.New("record_header requires distinct nonempty column names")
		}
		seen[column] = true
	}
	return nil
}
