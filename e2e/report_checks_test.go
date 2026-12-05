//go:build e2e

package e2e_test

import (
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestReportChecks runs the report checks on the reports that are in the
// report directory already, when E2E_REPORT_CHECKS=only. CI runs the suite
// in shards with E2E_REPORT_CHECKS=later, puts the reports of all shards in
// one directory and then runs this test (make e2e-report-checks). With the
// variable empty, TestCLIs runs the checks when it ends, and this test skips.
func TestReportChecks(t *testing.T) {
	t.Parallel()

	checks, err := e2e.ReportChecks()
	if err != nil {
		t.Fatalf("report checks: %v", err)
	}

	if checks != e2e.ReportChecksOnly {
		t.Skipf("set %s=%s to check the reports of an earlier run", e2e.ReportChecksEnv, e2e.ReportChecksOnly)
	}

	runReportChecks(t, e2e.ReportDir())
}

// TestReportChecksRefusesAnUnknownValue proves that a value of
// E2E_REPORT_CHECKS that is not known is an error, so that a typing error in
// a CI job does not skip the checks.
func TestReportChecksRefusesAnUnknownValue(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]string{
		"":      e2e.ReportChecksAtEnd,
		"later": e2e.ReportChecksLater,
		"only":  e2e.ReportChecksOnly,
	} {
		got, err := e2e.ParseReportChecks(value)
		if err != nil || got != want {
			t.Errorf("%s=%q: got %q, %v, want %q, nil", e2e.ReportChecksEnv, value, got, err, want)
		}
	}

	for _, value := range []string{"Later", "now", "1", " only"} {
		if got, err := e2e.ParseReportChecks(value); err == nil {
			t.Errorf("%s=%q: got %q, nil, want an error", e2e.ReportChecksEnv, value, got)
		}
	}
}

// runReportChecks writes the summary of the reports in dir and checks the
// route coverage and the CLI contracts.
func runReportChecks(t *testing.T, dir string) {
	t.Helper()

	if err := e2e.WriteSummary(dir); err != nil {
		t.Errorf("write summary: %v", err)
	}

	// Fails for every served route that no step reached, so an endpoint can
	// never land without its e2e step again.
	checkRouteCoverage(t, dir)

	// Fails when a CLI version loses a route, a status or a field that its
	// contract file records, and lists the new reads of a version with no file.
	checkContracts(t, dir)
}
