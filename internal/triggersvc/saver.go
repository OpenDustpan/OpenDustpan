// Package triggersvc connects trigger checks to the principal records.
package triggersvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// SaverRecords is the trigger.SaverResolver over the principal records.
type SaverRecords struct {
	Records principal.RecordStore
}

// Saver implements trigger.SaverResolver. It finds the principal record with
// the subject now. A record that is missing, deleted or disabled is
// trigger.ErrSaverGone. The answer never carries the administrator flag, a
// token or a session: the grants of the record decide.
func (r SaverRecords) Saver(ctx context.Context, subject string) (trigger.SaverRecord, error) {
	// Defense in depth: the form of a subject that belongs to the server never
	// names a saver, whatever the records hold.
	if identity.IsNamespaceServiceSubject(subject) {
		return trigger.SaverRecord{}, trigger.ErrSaverGone
	}

	p, err := r.Records.GetPrincipalBySubject(ctx, subject)

	switch {
	case errors.Is(err, principal.ErrNotFound):
		return trigger.SaverRecord{}, trigger.ErrSaverGone
	case err != nil:
		return trigger.SaverRecord{}, fmt.Errorf("saver %q: %w", subject, err)
	case !p.DisabledAt.IsZero():
		return trigger.SaverRecord{}, trigger.ErrSaverGone
	case p.Subject != subject:
		return trigger.SaverRecord{}, trigger.ErrSaverGone
	}

	return trigger.SaverRecord{
		Principal: identity.Principal{
			Subject: p.Subject, DisplayName: p.DisplayName, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.Kind(p.Kind),
			Credential: identity.CredentialAccessToken, JobID: "",
		},
		ID: p.ID,
	}, nil
}
