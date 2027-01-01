// Package groupclaims holds the logic of the explicit group mappings that the
// SQL stores share: the principal.GroupMapper and the
// principal.GroupClaimApplier. Each store gives the package its reads and
// writes through small interfaces, so the rules exist once and each dialect
// only supplies its queries and its transaction.
package groupclaims

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// GroupInfo is the part of a group record that the rules read. TrustedBy is
// the subject that marked the group as trusted from the identity provider, or
// "" for a group that is not trusted.
type GroupInfo struct {
	Source                   string
	TrustedBy                string
	ClosedToIdentityProvider bool
}

// ProtectedGroups reports for each group ID in ids whether the group is
// protected. An error counts as protected for the groups that were asked for.
// The applier calls it in its transaction. It must read through r only, the
// reads of that transaction (access.Service.ProtectedGroupsIn).
type ProtectedGroups func(ctx context.Context, r principal.GroupReads, ids []string) (map[string]bool, error)

// protectedIn runs the check with the reads of the transaction tx.
func protectedIn(ctx context.Context, tx Tx, check ProtectedGroups, ids []string) (map[string]bool, error) {
	var answer map[string]bool

	err := tx.RunMemberCheck(ctx, func(ctx context.Context, r principal.GroupReads) error {
		var err error

		answer, err = check(ctx, r, ids)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("protected groups: %w", err)
	}

	return answer, nil
}

// Target is the part of a principal record that decides whether an identity
// provider may manage its groups. Subject is the subject of the principal: the
// cover check of an add reads the reach of the principal by it.
type Target struct {
	Subject    string
	Kind       principal.Kind
	Namespace  string
	BreakGlass bool
	Disabled   bool
}

// CoverCheck returns the check that an add of the principal caller to the
// group groupID runs in its write transaction: the reach of caller must cover
// the reach of each delegation grant of the group. The access service gives
// it (access.Service.GroupReachCheck). The check refuses with an error.
type CoverCheck func(ctx context.Context, caller identity.Principal, groupID string) principal.MemberCheck

// Reads is what the rules read about a principal.
type Reads interface {
	// Principal returns the target for the principal id, or
	// principal.ErrNotFound for a principal that does not exist or was
	// deleted.
	Principal(ctx context.Context, id string) (Target, error)
	// IsTempAdmin reports whether a temporary administrator record names the
	// principal.
	IsTempAdmin(ctx context.Context, id string) (bool, error)
}

// Pair is one stored mapping: a group value and the group it maps to.
type Pair struct {
	Value   string
	GroupID string
}

// MappingReads is what the mapper reads.
type MappingReads interface {
	Reads
	// Mappings returns the count of all stored mappings of the source and
	// the source ID, and the ones whose group exists and was not deleted.
	Mappings(ctx context.Context, source principal.MembershipSource, sourceID string) (int, []Pair, error)
}

// Membership is one current membership of a principal.
type Membership struct {
	GroupID  string
	Source   principal.MembershipSource
	SourceID string
	State    principal.MembershipState
	Pinned   bool
}

// ClaimReads is what one claim sync reads in its transaction.
type ClaimReads interface {
	Reads
	// Group returns the source and the closed flag of the group, and false
	// when the group does not exist or was deleted.
	Group(ctx context.Context, groupID string) (GroupInfo, bool, error)
	// FullSync reports whether the installation setting
	// principal.SettingFullSync is on. It reads the value in the transaction.
	FullSync(ctx context.Context) (bool, error)
	// Memberships returns each current membership of the principal.
	Memberships(ctx context.Context, principalID string) ([]Membership, error)
}

// Tx is the reads and the writes of one transaction.
type Tx interface {
	ClaimReads
	// AddMember inserts m, and reports false when a current membership of
	// the principal in the group exists already.
	AddMember(ctx context.Context, m principal.Membership) (bool, error)
	// EndMember ends the current membership at at. When the end would take
	// the last site administrator that can sign in, it keeps the membership
	// and returns access.ErrLastSiteAdministrator. The transaction stays
	// usable.
	EndMember(ctx context.Context, groupID, principalID string, at time.Time) (bool, error)
	// SuspendMember suspends the active membership of the principal in the
	// group at the time at: the member loses the rights of the group at once
	// and the record stays. It returns false when no active membership was
	// suspended, and access.ErrLastSiteAdministrator, with no change, when the
	// suspension would take the last site administrator that can sign in.
	SuspendMember(ctx context.Context, groupID, principalID string, at time.Time) (bool, error)
	// Append validates and appends one audit entry in the scope @server.
	Append(ctx context.Context, e audit.Entry) error
	// RunMemberCheck runs check with the reads of the transaction, the reads
	// that a member add through the principal service gives to its check.
	// They also implement the reach reads of the access package, so the
	// cover check reads in the transaction.
	RunMemberCheck(ctx context.Context, check principal.MemberCheck) error
}

// Runner runs the changes of one call in one transaction.
type Runner interface {
	Reads
	// InTx validates e, then runs fn in one transaction. An error from fn
	// rolls everything back, the audit entries too.
	InTx(ctx context.Context, e audit.Entry, fn func(Tx) error) error
}

// Mapper implements principal.GroupMapper over the stored mappings.
type Mapper struct {
	reads MappingReads
}

var _ principal.GroupMapper = (*Mapper)(nil)

// NewMapper returns a Mapper that reads with r.
func NewMapper(r MappingReads) *Mapper {
	return &Mapper{reads: r}
}

// checkMapInput is layer 1 of the mapper: the boundary. The applier checks
// the same limits, and the mapper does not rely on it, so a second caller
// cannot send a hostile value to the store.
func checkMapInput(source principal.MembershipSource, sourceID string, values []string) error {
	if err := principal.ValidateGroupSource(source, sourceID); err != nil {
		return err
	}

	if len(values) > principal.MaxGroupClaimValues {
		return fmt.Errorf("%w: %d group values, the limit is %d",
			principal.ErrInvalid, len(values), principal.MaxGroupClaimValues)
	}

	for _, v := range values {
		if err := principal.ValidateGroupValue(v); err != nil {
			return err
		}
	}

	return nil
}

// MapGroups implements principal.GroupMapper. It reads only the mappings of
// the source and the source ID, compares each value byte for byte, and
// returns only groups that exist.
func (m *Mapper) MapGroups(
	ctx context.Context, principalID string, source principal.MembershipSource, sourceID string, values []string,
) (map[string][]string, error) {
	if err := checkMapInput(source, sourceID, values); err != nil {
		return nil, err
	}

	target, err := m.reads.Principal(ctx, principalID)
	if err != nil {
		return nil, fmt.Errorf("read the principal: %w", err)
	}

	total, live, err := m.reads.Mappings(ctx, source, sourceID)
	if err != nil {
		return nil, fmt.Errorf("read the group mappings: %w", err)
	}

	if total == 0 {
		return nil, principal.ErrNoGroupMapping
	}

	out := make(map[string][]string)

	// The groups of the installation are not in the home of a principal of a
	// namespace.
	if target.Namespace != "" {
		return out, nil
	}

	wanted := make(map[string]bool, len(values))
	for _, v := range values {
		wanted[v] = true
	}

	for _, p := range live {
		// Defense in depth: the query keeps the claim value of the source and
		// the source ID only. This check compares the bytes again, so a store
		// that compares values with a collation never maps a value that
		// differs in case.
		if wanted[p.Value] && !slices.Contains(out[p.Value], p.GroupID) {
			out[p.Value] = append(out[p.Value], p.GroupID)
		}
	}

	return out, nil
}

// Applier implements principal.GroupClaimApplier.
type Applier struct {
	runner    Runner
	mapper    principal.GroupMapper
	protected ProtectedGroups
	cover     CoverCheck
}

var _ principal.GroupClaimApplier = (*Applier)(nil)

// errProtectedUnavailable is the error of the default protected-groups check.
var errProtectedUnavailable = errors.New("protected-groups check unavailable")

// errCoverUnavailable is the error of the default cover check.
var errCoverUnavailable = errors.New("cover check unavailable")

// NewApplier returns an Applier that changes memberships with r and reads
// the mapping with m. protected reports the groups that are protected. A nil
// protected function treats every group as protected. cover gives the cover
// check of each add. A nil cover refuses each add.
func NewApplier(r Runner, m principal.GroupMapper, protected ProtectedGroups, cover CoverCheck) *Applier {
	if protected == nil {
		protected = func(context.Context, principal.GroupReads, []string) (map[string]bool, error) {
			return nil, errProtectedUnavailable
		}
	}

	if cover == nil {
		cover = func(context.Context, identity.Principal, string) principal.MemberCheck {
			return func(context.Context, principal.GroupReads) error { return errCoverUnavailable }
		}
	}

	return &Applier{runner: r, mapper: m, protected: protected, cover: cover}
}

// ApplyGroupClaims implements principal.GroupClaimApplier. It applies the
// closed-group rule, the protected-group rule and the cover rule for the
// sources scim, claim and ldap. A closed group refuses the add. A protected
// group refuses the add, unless a person marked the group as trusted from the
// identity provider or full sync is on. While full sync is on, each removal
// ends the membership with no suspension. The server derives "protected" from the reach of the
// group. An error of that check counts as protected. The cover rule refuses
// an add when the reach of the member does not cover the reach of each
// delegation grant of the group, as a member add through the API does. It runs
// in the write transaction. An error of that check refuses the add too.
func (a *Applier) ApplyGroupClaims(
	ctx context.Context, e audit.Entry, c principal.GroupClaims,
) (principal.GroupClaimResult, error) {
	var none principal.GroupClaimResult

	// Layer 1: the boundary.
	if err := c.Validate(); err != nil {
		return none, err
	}

	if !c.Present {
		return none, nil
	}

	values := unique(c.Groups)

	// Layer 3 and layer 4: the principal must be a person that the identity
	// provider can manage. The check runs again in the transaction.
	if err := checkTarget(ctx, a.runner, c.PrincipalID); err != nil {
		return none, err
	}

	mapped, err := a.mapper.MapGroups(ctx, c.PrincipalID, c.Source, c.SourceID, values)
	if errors.Is(err, principal.ErrNoGroupMapping) {
		return a.noMapping(ctx, e, c, values)
	}

	if err != nil {
		return none, fmt.Errorf("map the group values: %w", err)
	}

	plan := planGroups(values, mapped)
	var res principal.GroupClaimResult

	member, checks, err := a.coverChecks(ctx, c.PrincipalID, plan.groups)
	if err != nil {
		return none, err
	}

	err = a.runner.InTx(ctx, e, func(tx Tx) error {
		if sourceErr := checkSource(ctx, tx, &c); sourceErr != nil {
			return sourceErr
		}

		protected, protectErr := protectedIn(ctx, tx, a.protected, plan.groups)
		r := &run{
			tx: tx, e: e, c: c, protected: protected, protectErr: protectErr, check: a.protected, member: member,
			checks: checks,
			res: &principal.GroupClaimResult{
				Added: nil, Removed: nil, Suspended: nil, Refused: nil, Unmapped: nil, NoMapping: false,
			},
			fullSync: false,
		}

		if applyErr := r.apply(ctx, plan); applyErr != nil {
			return applyErr
		}

		res = *r.res

		return nil
	})
	if err != nil {
		return none, err
	}

	return res, nil
}

// checkSource runs the check of the claims c in the transaction of tx, before a change.
func checkSource(ctx context.Context, tx Tx, c *principal.GroupClaims) error {
	if c.SourceCheck == nil {
		return nil
	}

	if err := tx.RunMemberCheck(ctx, c.SourceCheck); err != nil {
		return fmt.Errorf("check the source of the group claims: %w", err)
	}

	return nil
}

// coverChecks reads the subject of the principal principalID and returns it
// with the cover check of an add to each group of groups. The checks read the
// installation setting before the transaction, as a member add through the API
// does, and read the grants in the transaction.
func (a *Applier) coverChecks(
	ctx context.Context, principalID string, groups []string,
) (string, map[string]principal.MemberCheck, error) {
	t, err := a.runner.Principal(ctx, principalID)
	if err != nil {
		return "", nil, fmt.Errorf("read the principal: %w", err)
	}

	caller := identity.Principal{
		Subject: t.Subject, DisplayName: t.Subject, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: "", JobID: "",
	}

	checks := make(map[string]principal.MemberCheck, len(groups))
	for _, gid := range groups {
		checks[gid] = a.cover(ctx, caller, gid)
	}

	return t.Subject, checks, nil
}

// noMapping fails closed for a source with no mapping: it joins no group,
// changes no membership and writes one audit entry.
func (a *Applier) noMapping(
	ctx context.Context, e audit.Entry, c principal.GroupClaims, values []string,
) (principal.GroupClaimResult, error) {
	err := a.runner.InTx(ctx, e, func(tx Tx) error {
		if err := checkSource(ctx, tx, &c); err != nil {
			return err
		}

		if err := checkTarget(ctx, tx, c.PrincipalID); err != nil {
			return err
		}

		r := &run{
			tx: tx, e: e, c: c, protected: nil, protectErr: nil, check: nil, member: "", checks: nil, res: nil,
			fullSync: false,
		}

		return tx.Append(ctx, r.entry(principal.AuditActionClaimNoMapping, audit.OutcomeDenied,
			"principal:"+c.PrincipalID, change("valueCount", strconv.Itoa(len(values)))))
	})
	if err != nil {
		return principal.GroupClaimResult{}, err
	}

	return principal.GroupClaimResult{
		Added: nil, Removed: nil, Suspended: nil, Refused: nil, Unmapped: values, NoMapping: true,
	}, nil
}

// run is one call of ApplyGroupClaims inside its transaction.
type run struct {
	tx         Tx
	e          audit.Entry
	c          principal.GroupClaims
	protected  map[string]bool
	protectErr error
	// check is the protected-groups check of the applier. remove calls it for
	// the groups that the claims no longer name.
	check ProtectedGroups
	// member is the subject of the principal that the cover checks read,
	// before the transaction.
	member string
	// checks holds the cover check of an add to each planned group.
	checks map[string]principal.MemberCheck
	res    *principal.GroupClaimResult
	// fullSync reports whether full sync is on, as apply read it in the
	// transaction.
	fullSync bool
}

// apply computes the adds and the removals and writes them with their audit
// entries.
func (r *run) apply(ctx context.Context, plan groupPlan) error {
	// Defense in depth: the check in ApplyGroupClaims ran before the mapper.
	// It runs again in the transaction so that a change between the two reads
	// never lets a disabled or special principal get a membership.
	if err := checkTarget(ctx, r.tx, r.c.PrincipalID); err != nil {
		return err
	}

	// The cover checks read the reach of the principal by the subject that
	// was read before the transaction. A subject that changed since then
	// would check another reach, so the call fails closed.
	t, err := r.tx.Principal(ctx, r.c.PrincipalID)
	if err != nil {
		return fmt.Errorf("read the principal: %w", err)
	}

	if t.Subject != r.member {
		return fmt.Errorf("%w: the subject of %s changed during the call", principal.ErrNotSignInTarget,
			principal.Ref(r.c.PrincipalID))
	}

	r.fullSync, err = r.tx.FullSync(ctx)
	if err != nil {
		return fmt.Errorf("read the full sync setting: %w", err)
	}

	current, err := r.tx.Memberships(ctx, r.c.PrincipalID)
	if err != nil {
		return fmt.Errorf("read the memberships: %w", err)
	}

	desired, unmapped := plan.groups, plan.unmapped
	r.res.Unmapped = unmapped

	held := make(map[string]bool, len(current))
	for i := range current {
		held[current[i].GroupID] = true
	}

	for _, gid := range desired {
		if err := r.add(ctx, gid, held); err != nil {
			return err
		}
	}

	if err := r.remove(ctx, current, desired); err != nil {
		return err
	}

	if len(unmapped) == 0 {
		return nil
	}

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimUnmapped, audit.OutcomeSuccess,
		"principal:"+r.c.PrincipalID, unmappedChanges(unmapped)...))
}

// refuse records the refusal of the group gid with the reason.
func (r *run) refuse(ctx context.Context, gid, reason string) error {
	r.res.Refused = append(r.res.Refused, gid)

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimRefuse, audit.OutcomeDenied,
		"group:"+gid, change("reason", reason)))
}

// protectionReason returns the reason to refuse an add to the group gid, or
// an empty string when the group is not protected. It fails closed: an
// unknown group or a failed check gives a reason.
func (r *run) protectionReason(gid string) string {
	protected, known := r.protected[gid]
	if r.protectErr != nil || !known {
		return "the group is protected (the protection check failed)"
	}

	if protected {
		return "the group is protected"
	}

	return ""
}

// coverReason returns the reason to refuse an add to the group gid when the
// cover check refuses it, or an empty string. It fails closed: a group with no
// check, and a check that fails, give a reason.
//
// Layer 4: authorization at the point of use, for the object. The check reads
// the grants of the group in the transaction. It does not rely on the
// protected-group rule, which refuses a different set of groups.
func (r *run) coverReason(ctx context.Context, gid string) string {
	check, ok := r.checks[gid]
	if !ok || check == nil {
		return "the member does not cover the reach of the group (no cover check)"
	}

	if err := r.tx.RunMemberCheck(ctx, check); err != nil {
		return "the member does not cover the reach of the group"
	}

	return ""
}

// add adds the membership in gid, or refuses the group.
func (r *run) add(ctx context.Context, gid string, held map[string]bool) error {
	info, ok, err := r.tx.Group(ctx, gid)
	if err != nil {
		return fmt.Errorf("read the group %s: %w", gid, err)
	}

	// Layer 4: authorization at the point of use, for the object. The mapper
	// returns only live groups, and this check does not rely on it. A group
	// that does not exist, was deleted or is kept by a directory never gets
	// a member from a claim, even when the mapper returned it.
	if !ok || principal.Source(info.Source) != principal.SourceLocal {
		return r.refuse(ctx, gid, "the group cannot take a member from a claim")
	}

	if info.ClosedToIdentityProvider {
		return r.refuse(ctx, gid, "the group is closed to the identity provider")
	}

	// The trust and full sync lift the protected-group rule only. The closed
	// switch is checked before it, and the cover rule after it.
	protection := r.protectionReason(gid)
	if protection != "" && info.TrustedBy == "" && !r.fullSync {
		return r.refuse(ctx, gid, protection)
	}

	// A principal that is a member of the group already, from any source,
	// keeps that membership and gets no second one.
	if held[gid] {
		return nil
	}

	if reason := r.coverReason(ctx, gid); reason != "" {
		return r.refuse(ctx, gid, reason)
	}

	added, err := r.tx.AddMember(ctx, principal.Membership{
		AddedAt: r.e.At, SuspendedAt: time.Time{}, GroupID: gid, PrincipalID: r.c.PrincipalID,
		Source: r.c.Source, SourceID: r.c.SourceID, State: principal.MembershipStateActive, Pinned: false,
	})
	if err != nil {
		return fmt.Errorf("add the membership in %s: %w", gid, err)
	}

	if !added {
		return nil
	}

	r.res.Added = append(r.res.Added, gid)

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimAdd, audit.OutcomeSuccess, "group:"+gid,
		r.whyAllowed(protection, info.TrustedBy)...))
}

// whyAllowed returns the changes of the entry of an add to a group with the
// protection reason protection: the reason, and the subject that set the trust
// or full sync. An add to a group that is not protected has none.
func (r *run) whyAllowed(protection, trustedBy string) []audit.Change {
	if protection == "" {
		return nil
	}

	if trustedBy != "" {
		return []audit.Change{change("reason", protection), change("trustedBy", trustedBy)}
	}

	return []audit.Change{change("reason", protection), change(principal.GroupFullSyncChangeKey, "on")}
}

// gone returns each active membership of the source and the source ID that the
// claims no longer name. It never returns a membership of another source or
// source ID, a pinned membership, or a suspended membership.
func (r *run) gone(current []Membership, desired []string) []*Membership {
	var gone []*Membership

	for i := range current {
		m := &current[i]

		// Defense in depth: the removal is for the source and the source ID of
		// the claims only. The loop checks the pair again for each row, so a
		// store that returns the memberships of another source never loses
		// one. A suspended membership stays suspended: only a person restores
		// it, and the claims never end it.
		if m.Source != r.c.Source || m.SourceID != r.c.SourceID || m.Pinned || slices.Contains(desired, m.GroupID) ||
			m.State != principal.MembershipStateActive {
			continue
		}

		gone = append(gone, m)
	}

	return gone
}

// remove ends each membership that gone returns. A membership in a protected
// group is suspended in place of the end, unless full sync is on.
func (r *run) remove(ctx context.Context, current []Membership, desired []string) error {
	gone := r.gone(current, desired)
	if len(gone) == 0 {
		return nil
	}

	reasons := r.removalProtection(ctx, gone)

	for _, m := range gone {
		reason := reasons[m.GroupID]
		if reason != "" && !r.fullSync {
			if err := r.suspend(ctx, m.GroupID, reason); err != nil {
				return err
			}

			continue
		}

		if err := r.end(ctx, m.GroupID, reason); err != nil {
			return err
		}
	}

	return nil
}

// removalProtection returns, for each group of gone, the reason to suspend the
// membership in place of the end, or an empty string when the removal ends
// it. It fails closed: a missing check, a failed check and a group with no
// answer give a reason, so the membership is suspended and not ended. The
// reason names the cause, for the audit entry of the suspension.
func (r *run) removalProtection(ctx context.Context, gone []*Membership) map[string]string {
	ids := make([]string, 0, len(gone))
	for _, m := range gone {
		ids = append(ids, m.GroupID)
	}

	out := make(map[string]string, len(ids))

	var (
		answer map[string]bool
		err    error
	)

	if r.check != nil {
		answer, err = protectedIn(ctx, r.tx, r.check, ids)
	}

	for _, id := range ids {
		protected, known := answer[id]

		switch {
		case r.check == nil || err != nil || !known:
			out[id] = "the group is protected (the protection check failed)"
		case protected:
			out[id] = "the group is protected"
		default:
			out[id] = ""
		}
	}

	return out
}

// suspend suspends the membership in the protected group gid for the reason.
// The member loses the rights of the group at once, and the record stays.
func (r *run) suspend(ctx context.Context, gid, reason string) error {
	suspended, err := r.tx.SuspendMember(ctx, gid, r.c.PrincipalID, r.e.At)
	if errors.Is(err, access.ErrLastSiteAdministrator) {
		return r.keepLastSiteAdministrator(ctx, gid)
	}

	if err != nil {
		return fmt.Errorf("suspend the membership in %s: %w", gid, err)
	}

	if !suspended {
		return nil
	}

	r.res.Suspended = append(r.res.Suspended, gid)

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimSuspend, audit.OutcomeSuccess, "group:"+gid,
		change("reason", reason)))
}

// keepLastSiteAdministrator records that the membership in gid stays, because
// its end or its suspension would leave the installation with no site
// administrator. The call carries on with the other groups.
func (r *run) keepLastSiteAdministrator(ctx context.Context, gid string) error {
	r.res.Refused = append(r.res.Refused, gid)

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimRefuse, audit.OutcomeDenied,
		"group:"+gid, change("reason", "the removal would leave no site administrator")))
}

// end ends the membership in the group gid. protection is the reason that the
// group is protected, or "". A protected group reaches it only with full sync,
// and the entry then names both.
func (r *run) end(ctx context.Context, gid, protection string) error {
	ended, err := r.tx.EndMember(ctx, gid, r.c.PrincipalID, r.e.At)
	if errors.Is(err, access.ErrLastSiteAdministrator) {
		return r.keepLastSiteAdministrator(ctx, gid)
	}

	if err != nil {
		return fmt.Errorf("end the membership in %s: %w", gid, err)
	}

	if !ended {
		return nil
	}

	r.res.Removed = append(r.res.Removed, gid)

	return r.tx.Append(ctx, r.entry(principal.AuditActionClaimRemove, audit.OutcomeSuccess, "group:"+gid,
		r.whyAllowed(protection, "")...))
}

// entry returns the audit entry of one effect of the claims, from the entry
// of the call.
func (r *run) entry(action string, outcome audit.Outcome, object string, extra ...audit.Change) audit.Entry {
	out := r.e
	out.Action = action
	out.Object = object
	out.Outcome = outcome
	out.ObjectID = ""
	out.Changes = append([]audit.Change{
		change("principal", r.c.PrincipalID),
		change("source", string(r.c.Source)),
		change("sourceId", r.c.SourceID),
	}, extra...)

	return out
}

// change returns the audit change of the key with the new text.
func change(key, text string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: text, Layer: "", TakesEffect: ""}
}

// checkTarget returns why an identity provider cannot manage the groups of
// the principal id, or nil.
func checkTarget(ctx context.Context, r Reads, id string) error {
	t, err := r.Principal(ctx, id)
	if err != nil {
		return fmt.Errorf("read the principal: %w", err)
	}

	switch {
	case t.Kind != principal.KindPerson || t.Namespace != "" || t.BreakGlass:
		return fmt.Errorf("%w: %s", principal.ErrNotSignInTarget, principal.Ref(id))
	case t.Disabled:
		return fmt.Errorf("%w: %s", principal.ErrDisabled, principal.Ref(id))
	}

	temp, err := r.IsTempAdmin(ctx, id)
	if err != nil {
		return fmt.Errorf("read the temporary administrator record of %s: %w", principal.Ref(id), err)
	}

	if temp {
		return fmt.Errorf("%w: %s is a temporary administrator", principal.ErrNotSignInTarget, principal.Ref(id))
	}

	return nil
}

// groupPlan is what the values of a call map to: the sorted group IDs, and
// the values that map to no group in the order of the values.
type groupPlan struct {
	groups   []string
	unmapped []string
}

// planGroups maps the values with the answer of the mapper.
func planGroups(values []string, mapped map[string][]string) groupPlan {
	var plan groupPlan

	for _, v := range values {
		ids := mapped[v]
		if len(ids) == 0 {
			plan.unmapped = append(plan.unmapped, v)

			continue
		}

		for _, id := range ids {
			if !slices.Contains(plan.groups, id) {
				plan.groups = append(plan.groups, id)
			}
		}
	}

	slices.Sort(plan.groups)

	return plan
}

// unique returns the values of in, each once, in order.
func unique(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))

	for _, v := range in {
		if seen[v] {
			continue
		}

		seen[v] = true

		out = append(out, v)
	}

	return out
}

// unmappedChanges returns the count of the unmapped values and at most
// principal.MaxUnmappedAudited of them.
func unmappedChanges(unmapped []string) []audit.Change {
	changes := []audit.Change{change("unmappedCount", strconv.Itoa(len(unmapped)))}

	for i, v := range unmapped {
		if i == principal.MaxUnmappedAudited {
			break
		}

		changes = append(changes, change(fmt.Sprintf("unmapped.%02d", i+1), v))
	}

	return changes
}
