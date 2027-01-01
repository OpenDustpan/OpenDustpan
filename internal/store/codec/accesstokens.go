package codec

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/principal"
)

// AccessTokenRow is the column representation of an access token without
// its digest. A nullable time is 0 when the column is NULL, and an absent
// replaced_by is "".
type AccessTokenRow struct {
	IPAllowlist  string
	ID           string
	PrincipalID  string
	Name         string
	Kind         string
	ReplacedBy   string
	CreatedBy    string
	MakerID      string
	CreatedAtMs  int64
	ExpiresAtMs  int64
	LastUsedAtMs int64
	RevokedAtMs  int64
	DisabledAtMs int64
}

// FromAccessTokenRow converts a row into a domain token. A row of a kind that
// the domain does not know gives accesstoken.ErrUnknownKind and no token. A row
// whose IP allowlist does not decode gives accesstoken.IPAllowlistError and the
// token with an unreadable list, which contains no address. Only the lookup by
// digest reads that token, to refuse an ended token with its own reason.
func FromAccessTokenRow(row AccessTokenRow) (accesstoken.Token, error) {
	if !accesstoken.Kind(row.Kind).Valid() {
		return accesstoken.Token{}, &accesstoken.UnknownKindError{
			ID:          row.ID,
			PrincipalID: row.PrincipalID,
			Kind:        row.Kind,
		}
	}

	// Defense in depth: the service and the restore check the maker ID too.
	// This check stays so that a row that a database tool or another version
	// wrote never gives a maker ID that is not a principal ID.
	if row.MakerID != "" && !principal.ValidID(row.MakerID) {
		return accesstoken.Token{}, fmt.Errorf("access token %q: %w", row.ID, accesstoken.ErrInvalidMakerID)
	}

	tok := accesstoken.Token{
		CreatedAt:   FromMillis(row.CreatedAtMs),
		ExpiresAt:   FromMillis(row.ExpiresAtMs),
		LastUsedAt:  FromOptionalMillis(row.LastUsedAtMs),
		RevokedAt:   FromOptionalMillis(row.RevokedAtMs),
		DisabledAt:  FromOptionalMillis(row.DisabledAtMs),
		ID:          row.ID,
		PrincipalID: row.PrincipalID,
		Name:        row.Name,
		Kind:        accesstoken.Kind(row.Kind),
		ReplacedBy:  row.ReplacedBy,
		CreatedBy:   row.CreatedBy,
		MakerID:     row.MakerID,
	}

	if len(row.IPAllowlist) > ipallow.MaxListBytes {
		return tok.WithUnreadableIPAllowlist(), &accesstoken.IPAllowlistError{TokenID: row.ID}
	}

	list, err := ipallow.DecodeList(row.IPAllowlist)
	if err != nil {
		return tok.WithUnreadableIPAllowlist(), &accesstoken.IPAllowlistError{TokenID: row.ID}
	}

	return tok.WithIPAllowlist(list), nil
}

// TokenListChange holds the proposed list and the restriction on the write.
type TokenListChange struct {
	Next       ipallow.List
	NarrowOnly bool
}

// Check compares the proposed list with the locked row before the write.
func (change TokenListChange) Check(row AccessTokenRow, at time.Time) error {
	tok, err := FromAccessTokenRow(row)
	if err != nil {
		return err
	}
	if tok.StatusAt(at) != accesstoken.StatusActive || tok.ReplacedBy != "" {
		return accesstoken.ErrEnded
	}

	// Defense in depth: compare with the current row in the write transaction.
	// A caller can have read a list that another request has since narrowed.
	old := tok.IPAllowlist()
	widens := !old.IsEmpty() && (change.Next.IsEmpty() || !old.Covers(change.Next))
	if widens && change.NarrowOnly {
		return accesstoken.ErrListWidening
	}
	return nil
}

// AccessTokenOwnerRow is the column representation of the owner of a
// token.
type AccessTokenOwnerRow struct {
	ID           string
	Subject      string
	DisplayName  string
	Kind         string
	DisabledAtMs int64
	ActiveAtMs   int64
	BreakGlass   bool
	External     bool
}

// FromAccessTokenOwnerRow converts a row into the owner of a token.
func FromAccessTokenOwnerRow(row AccessTokenOwnerRow) accesstoken.Owner {
	return accesstoken.Owner{
		ActiveAt:    FromMillis(row.ActiveAtMs),
		DisabledAt:  FromOptionalMillis(row.DisabledAtMs),
		ID:          row.ID,
		Subject:     row.Subject,
		DisplayName: row.DisplayName,
		Kind:        principal.Kind(row.Kind),
		BreakGlass:  row.BreakGlass,
		External:    row.External,
	}
}

// Status codes of a token list filter in the queries.
const (
	accessTokenFilterAll int64 = iota
	accessTokenFilterActive
	accessTokenFilterExpiring
	accessTokenFilterEnded
)

// AccessTokenListQuery is the column representation of an
// accesstoken.Query: Status is the code of the filter, AtMs its time and
// SoonMs the end of the expiring window. AfterMs and AfterID count only
// when HasAfter is set.
type AccessTokenListQuery struct {
	PrincipalID string
	AfterID     string
	Status      int64
	AtMs        int64
	SoonMs      int64
	AfterMs     int64
	HasAfter    bool
}

// ToAccessTokenListQuery converts q into its columns.
func ToAccessTokenListQuery(q accesstoken.Query) AccessTokenListQuery {
	status := map[accesstoken.Filter]int64{
		accesstoken.FilterAll:      accessTokenFilterAll,
		accesstoken.FilterActive:   accessTokenFilterActive,
		accesstoken.FilterExpiring: accessTokenFilterExpiring,
		accesstoken.FilterEnded:    accessTokenFilterEnded,
	}[q.Filter]

	return AccessTokenListQuery{
		PrincipalID: q.PrincipalID,
		AfterID:     q.AfterID,
		Status:      status,
		AtMs:        Millis(q.At),
		SoonMs:      Millis(q.At.Add(accesstoken.ExpiringWithin)),
		AfterMs:     Millis(q.AfterCreatedAt),
		HasAfter:    q.HasAfter,
	}
}

// AccessTokenPolicyRow is the column representation of the token policy.
// DisableBreakGlass stays for the database column, which this change does
// not drop. The server always reads and writes it as false: the setting is
// no longer supported.
type AccessTokenPolicyRow struct {
	MaxLifetimeMs     int64
	InactivityMs      int64
	UpdatedAtMs       int64
	DisableTokens     bool
	DisableAccounts   bool
	DisableBreakGlass bool
	// ExchangeLifetimeMs is the lifetime of an exchanged workload token.
	ExchangeLifetimeMs int64
}

// FromAccessTokenPolicyRow converts a row into the policy. An update time
// of 0 is the zero time: the seeded defaults. The break-glass disable is
// always false.
func FromAccessTokenPolicyRow(row AccessTokenPolicyRow) accesstoken.Policy {
	return accesstoken.Policy{
		UpdatedAt:         FromOptionalMillis(row.UpdatedAtMs),
		MaxLifetime:       time.Duration(row.MaxLifetimeMs) * time.Millisecond,
		Inactivity:        time.Duration(row.InactivityMs) * time.Millisecond,
		DisableTokens:     row.DisableTokens,
		DisableAccounts:   row.DisableAccounts,
		DisableBreakGlass: false,
		ExchangeLifetime:  time.Duration(row.ExchangeLifetimeMs) * time.Millisecond,
	}
}

// ToAccessTokenPolicyRow converts the policy into its columns. It always
// writes the break-glass disable as false.
func ToAccessTokenPolicyRow(p accesstoken.Policy) AccessTokenPolicyRow {
	return AccessTokenPolicyRow{
		MaxLifetimeMs:      p.MaxLifetime.Milliseconds(),
		InactivityMs:       p.Inactivity.Milliseconds(),
		UpdatedAtMs:        OptionalMillis(p.UpdatedAt),
		DisableTokens:      p.DisableTokens,
		DisableAccounts:    p.DisableAccounts,
		DisableBreakGlass:  false,
		ExchangeLifetimeMs: p.ExchangeLifetime.Milliseconds(),
	}
}
