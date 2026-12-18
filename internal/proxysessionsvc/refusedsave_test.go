package proxysessionsvc_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/runner"
)

// refusedField returns the field that the change list of e names.
func refusedField(e audit.Entry) string {
	for _, c := range e.Changes {
		if c.Key == "field" {
			return c.New
		}
	}

	return ""
}

// TestPutSettingsRefusalWritesDeniedEntry is the table of the service layer:
// a save that a check refuses writes one denied entry that names the field and
// holds no value of the request.
func TestPutSettingsRefusalWritesDeniedEntry(t *testing.T) {
	t.Parallel()

	const marker = "ZZ-marker"

	tests := []struct {
		name  string
		edit  func(*proxysessionsvc.PutRequest)
		field string
	}{
		{"range", func(r *proxysessionsvc.PutRequest) { r.AllowedRanges = []string{marker} }, "allowedRanges"},
		{
			"upstream host",
			func(r *proxysessionsvc.PutRequest) { r.UpstreamURL = "https://" + marker + "_x.example:3128" },
			"upstreamProxy",
		},
		{
			"user name",
			func(r *proxysessionsvc.PutRequest) { r.Credential.Value.Username = marker + ":x" },
			"upstreamCredential.username",
		},
		{
			"credential with invalid UTF-8",
			func(r *proxysessionsvc.PutRequest) { r.Credential.Value.Password = marker + "\xff" },
			"upstreamCredential",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			req := putRequest(pool(poolA, nsAcme))
			tc.edit(req)

			_, err := f.svc.PutSettings(t.Context(), req)
			if !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("PutSettings = %v, want %v", err, runner.ErrInvalid)
			}

			checkDeniedEntry(t, &f, tc.field, marker)
		})
	}
}

// checkDeniedEntry checks that the save wrote one denied entry for field and
// that the store wrote none.
func checkDeniedEntry(t *testing.T, f *fixture, field, marker string) {
	t.Helper()

	if n := len(f.settings.auditEntries()); n != 0 {
		t.Fatalf("the store wrote %d entries for a refused save, want 0", n)
	}

	denied := f.audit.all()
	if len(denied) != 1 {
		t.Fatalf("denied entries = %d, want 1", len(denied))
	}

	e := denied[0]
	if e.Outcome != audit.OutcomeDenied || e.Reason != proxysessionsvc.ReasonSettingsInvalid {
		t.Errorf("outcome %q reason %q, want denied and %q",
			e.Outcome, e.Reason, proxysessionsvc.ReasonSettingsInvalid)
	}

	if got := refusedField(e); got != field {
		t.Errorf("field = %q, want %q", got, field)
	}

	for _, c := range e.Changes {
		if strings.Contains(c.Key+c.New, marker) {
			t.Errorf("change %q holds the value", c.Key)
		}
	}
}

// TestRecordRefusedSaveAllowlistsTheField proves that the entry never holds a
// field name that the service did not fix: an unknown name is written as
// "other".
func TestRecordRefusedSaveAllowlistsTheField(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	req := putRequest(pool(poolA, nsAcme))

	f.svc.RecordRefusedSave(t.Context(), req.Pool, &req.Entry, "ZZ-marker\r\nX: y")
	f.svc.RecordRefusedSave(t.Context(), req.Pool, &req.Entry, proxysessionsvc.FieldBody)

	denied := f.audit.all()
	if len(denied) != 2 {
		t.Fatalf("entries = %d, want 2", len(denied))
	}

	if got := refusedField(denied[0]); got != proxysessionsvc.FieldOther {
		t.Errorf("unknown field written as %q, want %q", got, proxysessionsvc.FieldOther)
	}

	if got := refusedField(denied[1]); got != proxysessionsvc.FieldBody {
		t.Errorf("field = %q, want %q", got, proxysessionsvc.FieldBody)
	}
}
