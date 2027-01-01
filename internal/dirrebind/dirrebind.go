// Package dirrebind binds the ID of an LDAP sign-in provider to another
// directory URL. The principals of the provider stay, so each of them signs in
// through the new directory. Package dirrebindtest holds the conformance suite
// of its port.
package dirrebind

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/directoryconf"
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
	// ErrSubjectFixed reports a rebind that names another subject attribute
	// than the record. Each person would get a new account.
	ErrSubjectFixed = errors.New(
		"a rebind cannot change the subject attribute of a sign-in provider, so leave it out, " +
			"or make a new provider with a new ID",
	)
	// ErrSubjectMissing reports a rebind with no subject attribute for a provider
	// whose record does not hold one.
	ErrSubjectMissing = errors.New("the record of the sign-in provider is lost, so the rebind needs the subject " +
		"attribute that the provider had: entryUUID or objectGUID")
	// ErrReason reports a rebind with no reason.
	ErrReason = errors.New("a rebind needs a reason")
)

// Keys of the audit changes of a rebind.
const (
	AuditKeyDirectoryURL = "directoryURL"
	// AuditKeyRefusedURL is the key of the directory URL in the entry of a refused
	// create, change or rebind.
	AuditKeyRefusedURL = "refusedURL"
	// AuditKeySubject is the key of the subject attribute, which a rebind
	// writes only for a lost record.
	AuditKeySubject = "subjectAttribute"
)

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
	subject string
	reason  string
}

// New returns the rebind of the provider id to the directory
// URL rawURL at the time at. subject is the subject attribute of the provider, or
// empty: the record gives it, and only a lost record needs it. New returns
// session.ErrDirectorySubject for another attribute. It returns session.ErrInvalidProvider for an ID that is
// not valid, session.ErrDirectoryURL for a URL that session.NormalizeDirectoryURL refuses,
// ErrReason for no reason, and audit.ErrInvalidReason for a reason that
// the audit log refuses. No error holds the URL.
func New(id, rawURL, subject, reason string, at time.Time) (Rebind, error) {
	if !session.ValidProviderID(id) {
		return Rebind{}, fmt.Errorf("%w: the provider ID is not valid", session.ErrInvalidProvider)
	}

	u, err := session.NormalizeDirectoryURL(rawURL)
	if err != nil {
		return Rebind{}, err
	}

	if !session.ValidDirectoryHost(u) {
		return Rebind{}, fmt.Errorf("%w: the host must be an IP address or a DNS name of ASCII letters, digits, "+
			"hyphens and underscores, for example the xn-- form of an international name", session.ErrDirectoryURL)
	}

	if subject != "" && !session.ValidDirectorySubject(subject) {
		return Rebind{}, session.ErrDirectorySubject
	}

	if strings.TrimSpace(reason) == "" {
		return Rebind{}, ErrReason
	}

	err = audit.ValidateReason(reason)
	if err != nil {
		return Rebind{}, fmt.Errorf("the reason of the rebind: %w", err)
	}

	return Rebind{at: at.UTC(), id: id, url: u, subject: subject, reason: reason}, nil
}

// ID returns the provider ID.
func (r Rebind) ID() string { return r.id }

// At returns the time of the rebind.
func (r Rebind) At() time.Time { return r.at }

// URL returns the URL of the new directory in its normal form.
func (r Rebind) URL() string { return r.url }

// Binding returns the record of the new directory for the record rec that it
// replaces. The subject attribute comes from the record, or from the stored
// provider when the record holds none, or else from r.
// It returns the errors of Allow.
func (r Rebind) Binding(rec Record) (string, error) {
	// Defense in depth: a store asks Allow before it writes. This check stays
	// so that a new store cannot write a record that Allow refuses. It does not
	// rely on the store.
	if err := r.Allow(rec); err != nil {
		return "", err
	}

	binding, err := session.DirectoryBinding(r.url, r.subjectOf(rec))
	if err != nil {
		return "", fmt.Errorf("the binding of the directory: %w", err)
	}

	return binding, nil
}

// Record is what a store holds for a provider ID before a rebind.
type Record struct {
	// Binding is the recorded binding, or empty for no record.
	Binding string
	// StoredMode is the mode of the stored provider with the ID, or empty when
	// no stored provider has it.
	StoredMode session.ProviderMode
	// StoredSubject is the subject attribute of the stored LDAP provider with the
	// ID, or empty when no stored provider has it.
	StoredSubject string
	// StoredDirectory holds the settings of the stored LDAP provider, or nil for an ID
	// with none.
	StoredDirectory json.RawMessage
	// Principals counts the principals of the ID.
	Principals Principals
	// Memberships counts the memberships that sign-ins through the ID gave and that
	// did not end, also the suspended ones.
	Memberships int64
}

// Allow decides whether r may replace rec. It returns ErrNotDirectory when the
// record or the stored provider is of another kind, and for a lost record when
// the principals do not show that the ID was an LDAP provider: a directory
// would otherwise take the persons of another identity provider. It returns
// session.ErrProviderNotFound for an ID with no record and no principal,
// ErrSubjectFixed for another subject attribute than the one of the record or of
// the stored provider, also when these two differ, and
// ErrSubjectMissing when neither rec nor r has one. The zero Rebind is
// ErrInvalidProvider.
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

		return r.allowSubject(rec)
	}

	return r.allowLost(rec)
}

// Result is the effect of a rebind.
type Result struct {
	// OldURL is the directory URL before the rebind. It is empty for a lost
	// record, and a fixed text for a record that is not valid.
	OldURL string
	// NewURL is the recorded directory URL.
	NewURL string
	// Subject is the subject attribute of the provider.
	Subject string
	// SubjectWritten is true when the rebind wrote the subject attribute,
	// because the record held none.
	SubjectWritten bool
	// SessionsEnded is the number of console sessions that the rebind ended.
	SessionsEnded int64
	// Principals is the number of principals that sign in through the new
	// directory from now on.
	Principals int64
	// KeptMemberships is the number of the group memberships that sign-ins through
	// the provider gave and that stay. The next sign-in of a person that returns
	// groups computes the memberships of this person again.
	KeptMemberships int64
	// OldTransport and NewTransport tell how the bind password of the stored provider
	// goes to the old and to the new directory. They are empty for an ID with no
	// stored provider, because the operator has these settings.
	OldTransport, NewTransport string
}

// Effect returns the effect of r on rec with ended sessions.
func (r Rebind) Effect(rec Record, ended int64) Result {
	old := ""
	if rec.Binding != "" {
		old, _ = session.RecordedDirectory(rec.Binding)
	}

	return Result{
		OldTransport: rec.transport(""), NewTransport: rec.transport(r.url),
		OldURL: old, NewURL: r.url, Subject: r.subjectOf(rec),
		SubjectWritten: session.RecordedDirectorySubject(rec.Binding) == "",
		SessionsEnded:  ended, Principals: rec.Principals.Total, KeptMemberships: rec.Memberships,
	}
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

	if res.SubjectWritten {
		e.Changes = append(e.Changes, audit.Change{
			Key: AuditKeySubject, Old: nil, New: res.Subject, Layer: "", TakesEffect: "",
		})
	}

	if res.OldTransport != res.NewTransport {
		e.Changes = append(e.Changes, audit.Change{
			Key: directoryconf.TransportKey, Old: &res.OldTransport, New: res.NewTransport, Layer: "", TakesEffect: "",
		})
	}

	e.Reason = r.reason

	return session.WithSessionsEnded(e, res.SessionsEnded)
}

// Alert returns the notification of r for the administrators of the
// installation. subject is the subject of the caller.
func (r Rebind) Alert(subject string, res Result) notify.Notification {
	summary := fmt.Sprintf("%s changed the directory of the sign-in provider %s to %s. %d principals now sign in "+
		"through this directory.", subject, r.id, res.NewURL, res.Principals)
	attributes := map[string]string{
		"provider": r.id, "caller": subject, "old-url": res.OldURL, "new-url": res.NewURL,
		"sessions-ended": strconv.FormatInt(res.SessionsEnded, 10),
		"principals":     strconv.FormatInt(res.Principals, 10),
	}

	if res.SubjectWritten {
		// The record was lost. A wrong attribute gives each person a new account,
		// so the administrators see the attribute before the next sign-in.
		summary += fmt.Sprintf(" The rebind set the subject attribute %s. Check that the provider had this attribute.",
			res.Subject)
		attributes["subject-attribute"] = res.Subject
	}

	n := notify.Notification{
		ID:    ident.NewID(notify.IDPrefix),
		Type:  notify.SignInProviderRebound,
		Scope: notify.ServerScope(),
		Object: notify.NotificationsObject(
			notify.ServerScope(),
		),
		ObjectID:   "",
		Subject:    history.ServerSubject,
		Agent:      "",
		Severity:   notify.SeverityCritical,
		Summary:    summary,
		Links:      nil,
		Attributes: attributes,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  "",
		At:         r.at,
		Sequence:   0,
	}

	return n.Fit()
}

// transport returns how the bind password of the stored provider of rec goes to the
// directory at url, or to its stored directory for an empty url. An ID with no stored
// provider has an empty text.
func (rec Record) transport(url string) string {
	s, err := directoryconf.Parse(rec.StoredDirectory)
	if err != nil {
		return ""
	}

	return s.PasswordTransport(cmp.Or(url, s.URL))
}

// subjectOf returns the subject attribute of the provider of rec.
func (r Rebind) subjectOf(rec Record) string {
	return cmp.Or(session.RecordedDirectorySubject(rec.Binding), rec.StoredSubject, r.subject)
}

// allowLost is Allow for the lost record of rec.
func (r Rebind) allowLost(rec Record) error {
	switch p := rec.Principals; {
	case rec.StoredMode == session.ModeLDAP && p.Other == 0:
		// The stored provider shows that the ID is an LDAP provider.
		return r.allowSubject(rec)
	case p.Total == 0:
		return fmt.Errorf("%w: %s", session.ErrProviderNotFound, r.id)
	case p.Directory == 0 || p.Other > 0:
		return fmt.Errorf("%w: %q has no record, and its principals do not all come from an LDAP sign-in",
			ErrNotDirectory, r.id)
	default:
		return r.allowSubject(rec)
	}
}

// allowSubject checks the subject attribute of r against rec. A sign-in uses the
// attribute of the stored provider, and the people of the ID have the subjects of
// the recorded one. So a rebind cannot repair a record that names another
// attribute than the stored provider.
func (r Rebind) allowSubject(rec Record) error {
	recorded := session.RecordedDirectorySubject(rec.Binding)
	fixed := cmp.Or(recorded, rec.StoredSubject)

	switch {
	case recorded != "" && rec.StoredSubject != "" && rec.StoredSubject != recorded:
		return fmt.Errorf("%w: the record of the provider has %s, and its settings have %s, so restore a backup",
			ErrSubjectFixed, recorded, rec.StoredSubject)
	case fixed == "" && r.subject == "":
		return ErrSubjectMissing
	case fixed != "" && r.subject != "" && r.subject != fixed:
		return fmt.Errorf("%w: the provider has %s", ErrSubjectFixed, fixed)
	default:
		return nil
	}
}

// Check decides whether the caller of a rebind, or of a change that needs the same
// reach, may act for each principal and for each group with the IDs principals and
// groups: together they give the people of the provider their reach. A store runs it
// in the transaction of the change, with the reads of that transaction. An error
// refuses the change.
type Check = func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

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
	// Subject is the subject attribute of the provider. Only a provider whose
	// record was lost needs it.
	Subject string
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
	r, err := New(in.ProviderID, in.URL, in.Subject, in.Reason, s.now())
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
