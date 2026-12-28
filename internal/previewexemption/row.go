package previewexemption

import (
	"strings"
	"time"
)

// Row matches both generated SQL models. Zero marks an absent end or revocation.
type Row struct {
	ID, NamespaceID, UnitID, RuleID, Revision, ClassID, PrincipalID, CreatorID, Reason string
	CreatedAtMs                                                                        int64
	Expiry                                                                             string
	EndMs, RevokedAtMs                                                                 int64
}

// GrantPrefix identifies a stored exemption.
const (
	GrantPrefix  = "pex-"
	randomLength = 20
)

// Instant reports whether a time can round trip through both stores.
func Instant(t time.Time) bool {
	return t.UnixMilli() > 0 && t.UTC().Year() <= 9999 && time.UnixMilli(t.UnixMilli()).Equal(t)
}

// Encode converts a grant to storage columns.
func Encode(g Grant) Row {
	r := g.Record
	var endMs int64
	if !r.End.IsZero() {
		endMs = r.End.UnixMilli()
	}
	return Row{
		ID:          g.ID,
		NamespaceID: r.Scope.NamespaceID,
		UnitID:      r.Scope.UnitID,
		RuleID:      r.Scope.RuleID,
		Revision:    r.Scope.Revision,
		ClassID:     r.Scope.ClassID,
		PrincipalID: r.PrincipalID,
		CreatorID:   r.CreatorID,
		Reason:      r.Reason,
		CreatedAtMs: r.Created.UnixMilli(),
		Expiry:      string(r.Expiry),
		EndMs:       endMs,
		RevokedAtMs: 0,
	}
}

// Decode checks a grant against its expected scope.
// Defense in depth: a native restore can bypass both the port and its input validation.
func Decode(row Row, scope Scope) (Grant, error) {
	var end time.Time
	if row.EndMs != 0 {
		end = time.UnixMilli(row.EndMs).UTC()
	}
	r := Record{
		Scope: scope, PrincipalID: row.PrincipalID, CreatorID: row.CreatorID, Reason: row.Reason,
		Created: time.UnixMilli(row.CreatedAtMs).UTC(), Expiry: Expiry(row.Expiry), End: end,
	}
	g := Grant{ID: row.ID, Record: r}
	if _, err := New(r); err != nil || !Instant(r.Created) || r.End.Year() > 9999 || Encode(g) != row {
		return Grant{}, ErrUnavailable
	}
	if len(g.ID) != len(GrantPrefix)+randomLength || !strings.HasPrefix(g.ID, GrantPrefix) ||
		strings.Trim(g.ID[len(GrantPrefix):], "abcdefghijklmnopqrstuvwxyz234567") != "" {
		return Grant{}, ErrUnavailable
	}
	return g, nil
}
