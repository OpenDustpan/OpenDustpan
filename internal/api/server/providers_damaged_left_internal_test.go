package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// errRecordsDown is the failure of the read of the temporary administrators.
var errRecordsDown = errors.New("records down")

// oneTempAdmin is a tempadmin.Reader with one answer.
type oneTempAdmin struct {
	tempadmin.Reader

	err    error
	record tempadmin.TempAdmin
}

// tempAdminReader returns the reader that answers record and err.
func tempAdminReader(record tempadmin.TempAdmin, err error) oneTempAdmin {
	var r oneTempAdmin

	r.record, r.err = record, err

	return r
}

// GetTempAdminBySubject implements tempadmin.Reader.
func (r oneTempAdmin) GetTempAdminBySubject(context.Context, string) (tempadmin.TempAdmin, error) {
	return r.record, r.err
}

// TestRecoveryDisable is the hostile table of the exception of a temporary
// administrator in the handler.
func TestRecoveryDisable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 8, 21, 0, 0, 0, time.UTC)

	var record tempadmin.TempAdmin

	record.ExpiresAt = now.Add(time.Hour)

	ended, expired := record, record
	ended.EndedAt, expired.ExpiresAt = now.Add(-time.Minute), now

	off, on, name, version := false, true, "Corp", int64(1)

	var disable providerChangeRequest

	disable.Enabled, disable.Version = &off, &version

	enable, rename, header := disable, disable, disable
	enable.Enabled, rename.DisplayName, header.Header = &on, &name, new(providerHeaderChange)

	for title, tc := range map[string]struct {
		reader tempadmin.Reader
		err    error
		req    providerChangeRequest
		want   bool
	}{
		"a disable of an active one":  {reader: tempAdminReader(record, nil), req: disable, want: true, err: nil},
		"a server with no records":    {reader: nil, req: disable, want: false, err: nil},
		"a caller with no record":     {reader: tempAdminReader(record, tempadmin.ErrNotFound), req: disable, want: false, err: nil},
		"a record that ended":         {reader: tempAdminReader(ended, nil), req: disable, want: false, err: nil},
		"a record at its expiry":      {reader: tempAdminReader(expired, nil), req: disable, want: false, err: nil},
		"a disable with another name": {reader: tempAdminReader(record, nil), req: rename, want: false, err: nil},
		"a disable with a header":     {reader: tempAdminReader(record, nil), req: header, want: false, err: nil},
		"an enable":                   {reader: tempAdminReader(record, nil), req: enable, want: false, err: nil},
		"a read that fails": {
			reader: tempAdminReader(record, errRecordsDown), req: disable, want: false, err: errSignInPathUnknown,
		},
	} {
		var (
			h      Handler
			caller identity.Principal
		)

		h.tempAdmins, h.now = tc.reader, func() time.Time { return now }

		got, err := h.recoveryDisable(t.Context(), caller, tc.req)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s = %v, %v, want %v, %v", title, got, err, tc.want, tc.err)
		}
	}
}

// TestProviderLockoutTexts proves that no refusal of the removal of a provider
// tells the reader to set the password sign-in to "true": beside an identity
// provider, the server refuses each password sign-in.
func TestProviderLockoutTexts(t *testing.T) {
	t.Parallel()

	for _, refusal := range []*codedError{errProviderNoSignInPath, errProviderOnlyDamagedLeft} {
		if strings.Contains(refusal.message, "true") {
			t.Errorf("text = %q, want no value \"true\"", refusal.message)
		}
	}
}
