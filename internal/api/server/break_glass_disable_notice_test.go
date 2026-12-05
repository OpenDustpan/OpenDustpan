package server_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestBreakGlassDisableNoticeRegistered proves the catalog and the audit
// action of the notice exist. The handler tests of task 1.3 (a disable sends
// one notice, a refused disable sends none, a failed notice keeps the
// disable) are blocked until the spec names the wiring files; see
// SPEC-FINDING.md.
func TestBreakGlassDisableNoticeRegistered(t *testing.T) {
	t.Parallel()

	if !slices.Contains(notify.Types(), notify.BreakGlassDisabled) {
		t.Fatalf("Types() = %v, want it to contain break-glass.disabled", notify.Types())
	}

	if principal.AuditActionBreakGlassDisableNotice != "principal:break-glass-disable-notice" {
		t.Fatalf(
			"audit action = %q, want principal:break-glass-disable-notice",
			principal.AuditActionBreakGlassDisableNotice,
		)
	}
}
