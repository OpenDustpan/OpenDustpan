// Package dirrebind binds the ID of an LDAP sign-in provider to another
// directory URL. The principals of the provider stay, so each of them signs in
// through the new directory. Package dirrebindtest holds the conformance suite
// of its port.
package dirrebind

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var (
	// ErrNotDirectory reports a rebind of a provider ID that is not, or may
	// not be, the ID of an LDAP provider.
	ErrNotDirectory = errors.New("the sign-in provider is not an LDAP provider")
	// ErrReason reports a rebind with no reason.
	ErrReason = errors.New("a rebind needs a reason")
)

// AuditKeyDirectoryURL is the key of the audit change of a rebind.
const AuditKeyDirectoryURL = "directoryURL"

// Principals counts the principals whose subject has the prefix of one
// provider ID. A deleted principal counts too.
type Principals struct {
	// Total is the number of all of them.
	Total int64
	// Directory is the number of those that an LDAP sign-in made.
	Directory int64
	// Other is the number of those that another sign-in method or a sync made.
	// A principal that an administrator made is in Total only.
	Other int64
	// SignedIn is the number of those that a sign-in made or that signed in.
	SignedIn int64
}

// Rebind is a checked request to bind the ID of an LDAP provider to
// another directory. New is the only constructor, so a store
// never gets a URL or a reason that no check approved.
type Rebind struct {
	at      time.Time
	id      string
	url     string
	binding string
	reason  string
}

// New returns the rebind of the provider id to the directory
// URL rawURL at the time at. It returns session.ErrInvalidProvider for an ID that is
// not valid, session.ErrDirectoryURL for a URL that session.NormalizeDirectoryURL refuses,
// ErrReason for no reason, and audit.ErrInvalidReason for a reason that
// the audit log refuses. No error holds the URL.
func New(id, rawURL, reason string, at time.Time) (Rebind, error) {
	if !session.ValidProviderID(id) {
		return Rebind{}, fmt.Errorf("%w: the provider ID is not valid", session.ErrInvalidProvider)
	}

	u, err := session.NormalizeDirectoryURL(rawURL)
	if err != nil {
		return Rebind{}, err
	}

	if !validDirectoryHost(u) {
		return Rebind{}, fmt.Errorf("%w: the host must be an IP address or a DNS name of ASCII letters, digits, "+
			"hyphens and underscores, for example the xn-- form of an international name", session.ErrDirectoryURL)
	}

	if strings.TrimSpace(reason) == "" {
		return Rebind{}, ErrReason
	}

	err = audit.ValidateReason(reason)
	if err != nil {
		return Rebind{}, fmt.Errorf("the reason of the rebind: %w", err)
	}

	binding, err := session.DirectoryBinding(u)
	if err != nil {
		return Rebind{}, fmt.Errorf("the binding of the directory: %w", err)
	}

	return Rebind{at: at.UTC(), id: id, url: u, binding: binding, reason: reason}, nil
}

// The limits of a DNS name and of one label of it, in bytes.
const (
	maxHostName  = 253
	maxHostLabel = 63
)

// validDirectoryHost reports whether the host of the normalized directory URL
// rawURL is an IP address with no zone or a DNS name in ASCII. The host goes
// into the record, the audit entry and the alert.
func validDirectoryHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}

	host := u.Hostname()
	if addr, addrErr := netip.ParseAddr(host); addrErr == nil {
		return addr.Zone() == ""
	}

	if len(host) > maxHostName {
		return false
	}

	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > maxHostLabel || strings.ContainsFunc(label, notHostRune) ||
			strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}

	return true
}

// notHostRune reports whether c is outside the allowlist of a DNS label.
func notHostRune(c rune) bool {
	letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')

	return !letter && (c < '0' || c > '9') && c != '-' && c != '_'
}

// ID returns the provider ID.
func (r Rebind) ID() string { return r.id }

// At returns the time of the rebind.
func (r Rebind) At() time.Time { return r.at }

// Binding returns the record of the new directory.
func (r Rebind) Binding() string { return r.binding }

// Record is what a store holds for a provider ID before a rebind.
type Record struct {
	// Binding is the recorded binding, or empty for no record.
	Binding string
	// StoredMode is the mode of the stored provider with the ID, or empty when
	// no stored provider has it.
	StoredMode session.ProviderMode
	// Principals counts the principals of the ID.
	Principals Principals
}

// Allow decides whether r may replace rec. It returns ErrNotDirectory when the
// record or the stored provider is of another kind, and for a lost record when
// the principals do not show that the ID was an LDAP provider: a directory
// would otherwise take the persons of another identity provider. It returns
// session.ErrProviderNotFound for an ID with no record and no principal. The zero
// Rebind is ErrInvalidProvider.
func (r Rebind) Allow(rec Record) error {
	// Defense in depth: New never returns a zero value with no
	// error. This check stays so that a caller that ignores the error cannot
	// write an empty record. It does not rely on the service.
	if r.id == "" || r.url == "" || r.reason == "" {
		return fmt.Errorf("%w: an empty rebind", session.ErrInvalidProvider)
	}

	if rec.StoredMode != "" && rec.StoredMode != session.ModeLDAP {
		return fmt.Errorf("%w: the stored provider %q has the mode %q", ErrNotDirectory, r.id, rec.StoredMode)
	}

	if rec.Binding != "" {
		if _, ok := session.RecordedDirectory(rec.Binding); !ok {
			return fmt.Errorf("%w: the record of %q names another kind of provider", ErrNotDirectory, r.id)
		}

		return nil
	}

	switch p := rec.Principals; {
	case p.Total == 0:
		return fmt.Errorf("%w: %s", session.ErrProviderNotFound, r.id)
	case p.Directory == 0 || p.Other > 0:
		return fmt.Errorf("%w: %q has no record, and its principals do not all come from an LDAP sign-in",
			ErrNotDirectory, r.id)
	default:
		return nil
	}
}

// Result is the effect of a rebind.
type Result struct {
	// OldURL is the directory URL before the rebind. It is empty for a lost
	// record, and a fixed text for a record that is not valid.
	OldURL string
	// NewURL is the recorded directory URL.
	NewURL string
	// SessionsEnded is the number of console sessions that the rebind ended.
	SessionsEnded int64
	// Principals is the number of principals that sign in through the new
	// directory from now on.
	Principals int64
}

// Effect returns the effect of r on rec with ended sessions.
func (r Rebind) Effect(rec Record, ended int64) Result {
	old := ""
	if rec.Binding != "" {
		old, _ = session.RecordedDirectory(rec.Binding)
	}

	return Result{OldURL: old, NewURL: r.url, SessionsEnded: ended, Principals: rec.Principals.Total}
}

// Entry completes the audit entry e of the caller with the reason and the
// effect res of r.
func (r Rebind) Entry(e audit.Entry, res Result) audit.Entry {
	old := res.OldURL
	change := audit.Change{Key: AuditKeyDirectoryURL, Old: &old, New: res.NewURL, Layer: "", TakesEffect: ""}

	if old == "" {
		change.Old = nil
	}

	e.At = r.at
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Object = session.ProviderRef(r.id)
	e.Changes = append(slices.Clone(e.Changes), change)
	e.Reason = r.reason

	return session.WithSessionsEnded(e, res.SessionsEnded)
}

// Alert returns the notification of r for the administrators of the
// installation. subject is the subject of the caller.
func (r Rebind) Alert(subject string, res Result) notify.Notification {
	n := notify.Notification{
		ID:    ident.NewID(notify.IDPrefix),
		Type:  notify.SignInProviderRebound,
		Scope: notify.ServerScope(),
		Object: notify.NotificationsObject(
			notify.ServerScope(),
		),
		ObjectID: "",
		Subject:  history.ServerSubject,
		Agent:    "",
		Severity: notify.SeverityCritical,
		Summary: fmt.Sprintf("%s changed the directory of the sign-in provider %s to %s. %d principals now sign in "+
			"through this directory.", subject, r.id, res.NewURL, res.Principals),
		Links: nil,
		Attributes: map[string]string{
			"provider": r.id, "caller": subject, "old-url": res.OldURL, "new-url": res.NewURL,
			"sessions-ended": strconv.FormatInt(res.SessionsEnded, 10),
			"principals":     strconv.FormatInt(res.Principals, 10),
		},
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  "",
		At:         r.at,
		Sequence:   0,
	}

	return n.Fit()
}

// Check decides whether the caller of a rebind may act for each principal and
// for each group with the IDs principals and groups: together they give the
// people of the provider their reach. A store runs it in the transaction of the
// rebind, with the reads of that transaction. An error refuses the rebind.
type Check func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

// Store replaces the record of the directory of an LDAP provider.
type Store interface {
	// RebindDirectory binds the provider ID of r to the directory of r. In one
	// transaction it reads and locks the record, asks r.Allow, runs check with
	// each principal and each group that gives the people of the ID their
	// reach (a suspended membership and a group mapping count), writes the
	// record, ends each console session of a principal of the ID,
	// appends r.Entry(e) and stores r.Alert. An error changes nothing. It
	// returns the errors of check and of r.Allow, session.ErrInvalidProvider for a nil
	// check, and maintenance.ErrInMaintenance in maintenance mode.
	RebindDirectory(
		ctx context.Context, r Rebind, e audit.Entry, check Check,
	) (Result, error)
}

// Input is a request to bind an LDAP provider to another directory.
type Input struct {
	// ProviderID is the ID of a stored provider or of a provider of the
	// configuration of the server.
	ProviderID string
	// URL is the URL of the new directory.
	URL string
	// Reason is the reason of the caller. It is required.
	Reason string
}

// Service rebinds LDAP providers.
type Service struct {
	store Store
	now   func() time.Time
}

// NewService returns a service over store, with the clock now. It returns
// session.ErrMissingDependency for a nil store or clock.
func NewService(store Store, now func() time.Time) (*Service, error) {
	if store == nil || now == nil {
		return nil, fmt.Errorf("%w: the rebind of a sign-in provider", session.ErrMissingDependency)
	}

	return &Service{store: store, now: now}, nil
}

// Rebind binds the ID of an LDAP provider to another directory. Each principal
// of the ID then signs in through that directory, so check must refuse a
// caller who could not already act as each of them. The ID can come from the
// configuration of the server: the start refuses another URL until a rebind
// changes the record. It returns the errors of New and of
// Store.RebindDirectory.
func (s *Service) Rebind(
	ctx context.Context, e audit.Entry, in Input, check Check,
) (Result, error) {
	r, err := New(in.ProviderID, in.URL, in.Reason, s.now())
	if err != nil {
		return Result{}, err
	}

	// Defense in depth: the store refuses a nil check too. This guard stays so
	// that a store that ignores the check never runs. It does not rely on it.
	if check == nil {
		return Result{}, fmt.Errorf("%w: a rebind needs a check of the caller", session.ErrInvalidProvider)
	}

	res, err := s.store.RebindDirectory(ctx, r, e, check)
	if err != nil {
		return Result{}, fmt.Errorf("rebind sign-in provider %s: %w", in.ProviderID, err)
	}

	return res, nil
}
