package executor

import (
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"testing"
)

func TestDomainPreapprovalAndMerge(t *testing.T) {
	predicted := core.PermissionRequest{Capabilities: []string{core.CapNetOutbound}, Details: map[string]any{"outbound_domains": []string{"example.com"}}}
	a := escalationApproval{predicted: &predicted}
	if !a.requestCoveredBy(predicted) || a.requestCoveredBy(core.PermissionRequest{Capabilities: predicted.Capabilities}) || a.requestCoveredBy(core.PermissionRequest{Capabilities: predicted.Capabilities, Details: map[string]any{"outbound_domains": []string{"evil.com"}}}) {
		t.Fatal("domain preapproval widened")
	}
	merged := mergeSandboxArgs(map[string]any{"network": true, "outbound_domains": []string{"evil.com"}}, permission.SandboxProfile{OutboundDomains: []string{"example.com"}})
	domains, ok := merged["outbound_domains"].([]string)
	if !ok || domains == nil || len(domains) != 0 {
		t.Fatalf("merge lost empty intersection: %v", merged)
	}
	approval := approvalContextFromPermission(predicted)
	if len(approval.OutboundDomains) != 1 || approval.Clone().OutboundDomains[0] != "example.com" {
		t.Fatal("approval lost domain scope")
	}

	// Denied domains must be preserved in ApprovalContext and enforced in requestCoveredBy.
	predictedWithDeny := core.PermissionRequest{
		Capabilities: []string{core.CapNetOutbound},
		Details: map[string]any{
			"outbound_domains": []string{"*.example.com"},
			"denied_domains":   []string{"secret.example.com"},
		},
	}
	preapproved := escalationApproval{predicted: &predictedWithDeny}
	if !preapproved.requestCoveredBy(predictedWithDeny) {
		t.Fatal("exact denied_domains request was not covered")
	}
	if preapproved.requestCoveredBy(core.PermissionRequest{
		Capabilities: []string{core.CapNetOutbound},
		Details:      map[string]any{"outbound_domains": []string{"*.example.com"}},
	}) {
		t.Fatal("preapproval allowed dropping denied_domains")
	}
	if !preapproved.requestCoveredBy(core.PermissionRequest{
		Capabilities: []string{core.CapNetOutbound},
		Details:      map[string]any{"outbound_domains": []string{"api.example.com"}},
	}) {
		t.Fatal("preapproval rejected disjoint subdomain")
	}
	denyApproval := approvalContextFromPermission(predictedWithDeny)
	if len(denyApproval.DeniedDomains) != 1 || denyApproval.Clone().DeniedDomains[0] != "secret.example.com" {
		t.Fatalf("approval lost denied_domains: %+v", denyApproval)
	}
}
