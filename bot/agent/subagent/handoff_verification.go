package subagent

import (
	"fmt"
	"slices"
	"strings"

	"nekocode/bot/provider/types"
	"nekocode/protocol"
)

const maxVerificationChecks = 32

// VerificationCheck describes evidence coverage, not the task lifecycle or a
// host-certified verdict. A passing probe may still model the wrong scope.
type VerificationCheck = protocol.TaskReviewCheck

var verificationMethods = []string{"executed", "static", "manual", "unspecified"}
var verificationStatuses = []string{"passed", "failed", "blocked", "not_run"}

func verificationChecksSchema() types.Property {
	return types.Property{Type: "array", Description: "At most 32 checks; synthetic probes do not prove production reachability.", Items: &types.Property{Type: "object", Properties: map[string]types.Property{
		"name":        {Type: "string"},
		"method":      {Type: "string", Enum: verificationMethods, Description: "Optional. Omit for checks not performed. not_run is a status."},
		"status":      {Type: "string", Enum: verificationStatuses, Description: "Use not_run when no result was established."},
		"evidence":    {Type: "string", Description: "Command/assertion and result."},
		"entrypoint":  {Type: "string", Description: "Entrypoint; identify synthetic probes."},
		"scope":       {Type: "string", Description: "Coverage and applicability."},
		"limitations": {Type: "array", Items: &types.Property{Type: "string"}, Description: "Coverage limitations."},
	}, Required: []string{"name", "status", "evidence", "entrypoint", "scope", "limitations"}}}
}

func optionalVerificationChecks(args map[string]any) ([]VerificationCheck, handoffErrors) {
	raw, present := args["verification_checks"]
	if !present {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok || len(items) > maxVerificationChecks {
		return nil, handoffErrors{{-1, "verification_checks", fmt.Sprintf("must be an array of at most %d checks", maxVerificationChecks)}}
	}
	var errs handoffErrors
	var checks []VerificationCheck
	total := 0
	for i, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			errs = append(errs, handoffField{i, "", "must be an object"})
			continue
		}
		check := VerificationCheck{Method: "unspecified"}
		for _, field := range []struct {
			name   string
			target *string
		}{
			{"name", &check.Name}, {"evidence", &check.Evidence}, {"entrypoint", &check.Entrypoint}, {"scope", &check.Scope},
		} {
			value, err := requiredResultString(fields, field.name)
			if err != nil || len(value) > 4096 {
				errs = append(errs, handoffField{i, field.name, "requires a non-empty string of at most 4096 bytes"})
				continue
			}
			*field.target = value
			total += len(value)
		}
		check.Status, _ = fields["status"].(string)
		check.Status = strings.TrimSpace(check.Status)
		if !slices.Contains(verificationStatuses, check.Status) {
			errs = append(errs, handoffField{i, "status", "expected " + strings.Join(verificationStatuses, "/")})
		}
		if raw, present := fields["method"]; present {
			check.Method, _ = raw.(string)
			total += len(check.Method)
			if !slices.Contains(verificationMethods, check.Method) {
				errs = append(errs, handoffField{i, "method", "expected " + strings.Join(verificationMethods, "/") + "; not_run belongs in status"})
			}
		}
		total += len(check.Status)
		var err error
		check.Limitations, err = requiredResultStrings(fields, "limitations")
		if err != nil || len(check.Limitations) > 16 {
			errs = append(errs, handoffField{i, "limitations", "expected an array of at most 16 non-empty strings"})
		}
		for _, v := range check.Limitations {
			total += len(v)
		}
		checks = append(checks, check)
	}
	if total > 32<<10 {
		return nil, handoffErrors{{-1, "verification_checks", "exceeds 32 KiB; shorten the checks"}}
	}
	return checks, errs
}

func writeVerificationChecks(out *strings.Builder, checks []VerificationCheck) {
	out.WriteString("\n\nVerification coverage (worker-reported, scoped evidence; not proof of full validation):\n")
	if len(checks) == 0 {
		out.WriteString("- Not reported. Do not infer verification passed from task completion.")
		return
	}
	counts := map[string]int{}
	for _, check := range checks {
		counts[check.Status]++
	}
	fmt.Fprintf(out, "- passed=%d; failed=%d; blocked=%d; not_run=%d", counts["passed"], counts["failed"], counts["blocked"], counts["not_run"])
	for _, check := range checks {
		fmt.Fprintf(out, "\n- [%s] %s (method: %s)\n  Evidence: %s\n  Entrypoint: %s\n  Scope: %s", check.Status, check.Name, check.Method, check.Evidence, check.Entrypoint, check.Scope)
		for _, limit := range check.Limitations {
			fmt.Fprintf(out, "\n  Limitation: %s", limit)
		}
	}
}
