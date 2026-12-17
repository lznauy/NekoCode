package handoff

import (
	"fmt"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/provider/types"
)

const MaxVerificationChecks = 32

var verificationStatuses = []string{"passed", "failed", "blocked", "not_run"}

func verificationChecksSchema() types.Property {
	return types.Property{Type: "array", Description: fmt.Sprintf("At most %d checks; synthetic probes do not prove production reachability.", MaxVerificationChecks), Items: &types.Property{Type: "object", Properties: map[string]types.Property{
		"name":     {Type: "string", Description: "Identify the check and its target."},
		"status":   {Type: "string", Enum: slices.Clone(verificationStatuses), Description: "Use not_run when no result was established."},
		"evidence": {Type: "string", Description: "Method, scope, result and limitations."},
	}, Required: []string{"name", "status", "evidence"}}}
}

func optionalVerificationChecks(args map[string]any) ([]protocol.TaskReviewCheck, fieldErrors) {
	raw, present := args["verification_checks"]
	if !present {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok || len(items) > MaxVerificationChecks {
		return nil, fieldErrors{{-1, "verification_checks", fmt.Sprintf("must be an array of at most %d checks", MaxVerificationChecks)}}
	}
	var errs fieldErrors
	var checks []protocol.TaskReviewCheck
	total := 0
	for i, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			errs = append(errs, fieldError{i, "", "must be an object"})
			continue
		}
		check, issues := decodeVerificationCheck(i, fields)
		if len(issues) != 0 {
			errs = append(errs, issues...)
			continue
		}
		total += len(check.Name) + len(check.Evidence) + len(check.Status)
		checks = append(checks, check)
	}
	// Malformed fields must not consume the byte budget of other checks.
	// Recheck the total after merging a repair.
	if total > 32<<10 {
		return nil, fieldErrors{{-1, "verification_checks", "exceeds 32 KiB; shorten the checks"}}
	}
	if len(errs) != 0 {
		return nil, errs
	}
	return checks, nil
}

func decodeVerificationCheck(i int, fields map[string]any) (protocol.TaskReviewCheck, fieldErrors) {
	check := protocol.TaskReviewCheck{Method: "unspecified"}
	var errs fieldErrors
	read := func(name string) string {
		value, err := requiredResultString(fields, name)
		if err != nil || len(value) > 4096 {
			errs = append(errs, fieldError{i, name, "requires a non-empty string of at most 4096 bytes"})
			return ""
		}
		return value
	}
	check.Name = read("name")
	check.Evidence = read("evidence")
	check.Status, _ = fields["status"].(string)
	check.Status = strings.TrimSpace(check.Status)
	if !slices.Contains(verificationStatuses, check.Status) {
		errs = append(errs, fieldError{i, "status", "expected " + strings.Join(verificationStatuses, "/")})
	}
	return check, errs
}
