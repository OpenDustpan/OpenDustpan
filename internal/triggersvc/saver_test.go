package triggersvc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// records answers GetPrincipalBySubject with the principal or the error that
// the test set, whatever the subject.
type records struct {
	principal.RecordStore

	p   principal.Principal
	err error
}

func (r *records) GetPrincipalBySubject(_ context.Context, _ string) (principal.Principal, error) {
	return r.p, r.err
}

var errStoreDown = errors.New("store down")

func person(subject string) principal.Principal {
	return principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), DisabledAt: time.Time{}, ID: "prn-1",
		Subject: subject, DisplayName: "Ann", Kind: principal.KindPerson, Source: principal.SourceLocal,
		Namespace: "", GroupCount: 0, BreakGlass: true,
	}
}

// TestSaverHostile sends hostile records and subjects to the resolver. Each
// row holds a record that every other check would accept, so only one guard
// can refuse it.
func TestSaverHostile(t *testing.T) {
	t.Parallel()

	service := identity.NamespaceServiceSubject("acme")

	tests := []struct {
		name    string
		subject string
		store   records
		want    error
		notWant error
	}{
		{
			name: "the service subject never names a saver", subject: service,
			store: records{RecordStore: nil, p: person(service), err: nil}, want: trigger.ErrSaverGone, notWant: nil,
		},
		{
			name: "a missing record is gone", subject: "user:ann",
			store: records{RecordStore: nil, p: person("user:ann"), err: principal.ErrNotFound},
			want:  trigger.ErrSaverGone, notWant: nil,
		},
		{
			name: "a wrapped missing record is gone", subject: "user:ann",
			store: records{RecordStore: nil, p: person("user:ann"), err: fmt.Errorf("read: %w", principal.ErrNotFound)},
			want:  trigger.ErrSaverGone, notWant: nil,
		},
		{
			name: "a store error is not a saver that is gone", subject: "user:ann",
			store: records{RecordStore: nil, p: person("user:ann"), err: fmt.Errorf("read: %w", errStoreDown)},
			want:  errStoreDown, notWant: trigger.ErrSaverGone,
		},
		{
			name: "a disabled record is gone", subject: "user:ann",
			store: func() records {
				p := person("user:ann")
				p.DisabledAt = time.Unix(1, 0)
				return records{RecordStore: nil, p: p, err: nil}
			}(),
			want: trigger.ErrSaverGone, notWant: nil,
		},
		{
			name: "a record of another subject is gone", subject: "user:ann",
			store: records{RecordStore: nil, p: person("user:bob"), err: nil}, want: trigger.ErrSaverGone, notWant: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			store := tt.store
			got, err := triggersvc.SaverRecords{Records: &store}.Saver(t.Context(), tt.subject)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Saver = %v, want it to wrap %v", err, tt.want)
			}
			if tt.notWant != nil && errors.Is(err, tt.notWant) {
				t.Fatalf("Saver = %v, want it not to wrap %v", err, tt.notWant)
			}
			if got.ID != "" || got.Principal.Subject != "" {
				t.Fatalf("Saver = %+v, want no record", got)
			}
		})
	}
}

// TestSaverAnswersRecordWithoutAdmin checks that a valid record gives the
// subject and the stable ID, and never the administrator flag, a token or a
// job.
func TestSaverAnswersRecordWithoutAdmin(t *testing.T) {
	t.Parallel()

	store := &records{RecordStore: nil, p: person("user:ann"), err: nil}

	got, err := triggersvc.SaverRecords{Records: store}.Saver(t.Context(), "user:ann")
	if err != nil {
		t.Fatalf("Saver = %v", err)
	}

	p := got.Principal
	if got.ID != "prn-1" || p.Subject != "user:ann" || p.Kind != identity.Kind(principal.KindPerson) {
		t.Fatalf("Saver = %+v, want the record of user:ann", got)
	}
	if p.Admin || p.TemporaryAdministrator || p.TokenID != "" || p.JobID != "" ||
		!p.TokenExpiresAt.IsZero() || !p.TemporaryExpiresAt.IsZero() {
		t.Fatalf("Saver = %+v, want no administrator flag, token or job", p)
	}
}
