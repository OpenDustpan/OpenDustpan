package jobs_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestStartProfileRefusals proves that each refusal of a profile of the unit
// has its own code, and writes one denial entry with no text of the error.
func TestStartProfileRefusals(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		err    error
		status int
		code   string
	}{
		{job.ErrSecretsWithheld, http.StatusConflict, "job.secrets-withheld"},
		{profile.ErrAttachmentAuthority, http.StatusForbidden, "profile.attachment-authority"},
		{profile.ErrRetracted, http.StatusConflict, "profile.retracted"},
		{profile.ErrFinal, http.StatusUnprocessableEntity, "profile.final"},
		{profile.ErrNeverStore, http.StatusUnprocessableEntity, "profile.never-store"},
		{profile.ErrSecretVariable, http.StatusUnprocessableEntity, "profile.secret-variable"},
		{profile.ErrReference, http.StatusUnprocessableEntity, "profile.reference"},
		{profile.ErrImportCycle, http.StatusUnprocessableEntity, "profile.import-cycle"},
		{profile.ErrProvider, http.StatusUnprocessableEntity, "profile.provider"},
		{profile.ErrLimit, http.StatusUnprocessableEntity, "profile.limit"},
		{profile.ErrNotFound, http.StatusNotFound, "profile.not-found"},
		{profile.ErrInvalid, http.StatusBadRequest, "profile.invalid"},
	} {
		t.Run(row.code, func(t *testing.T) {
			t.Parallel()

			unit, err := identity.UnitObject("opentofu", "acme", "web")
			if err != nil {
				t.Fatal(err)
			}

			starter := newFakeStarter(t)
			starter.err = &job.StartRefusalError{
				Action: identity.ActionUnitRunPlan, Object: unit,
				Err: fmt.Errorf("profile attachment pat-1: %w", row.err),
			}
			entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
			h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

			rec := post(t, h, testToken, goodBody)
			if rec.Code != row.status || !strings.Contains(rec.Body.String(), `"errorCode":"`+row.code+`"`) {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), row.status, row.code)
			}

			if len(entries.entries) != 1 {
				t.Fatalf("entries = %d, want one denial", len(entries.entries))
			}

			e := entries.entries[0]
			if e.Outcome != audit.OutcomeDenied || e.Action != string(identity.ActionUnitRunPlan) ||
				!strings.Contains(e.Reason, "profile") || strings.Contains(e.Reason, "pat-1") {
				t.Errorf("entry = %+v, want a denial of the start for the profile", e)
			}
		})
	}
}

// TestStartProfileFailure proves that a failure of the server gives no text of
// the error and is not one of the refusals.
func TestStartProfileFailure(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	starter.err = errors.New("dial tcp 192.0.2.1: refused")
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(startsPlan()...), newFakeJobs(), starter, entries)

	rec := post(t, h, testToken, goodBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "192.0.2.1") {
		t.Errorf("answer = %d %s, want 500 with no text of the error", rec.Code, rec.Body.String())
	}
}
