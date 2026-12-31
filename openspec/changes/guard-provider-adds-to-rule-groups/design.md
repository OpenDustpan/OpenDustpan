## Context

The save paths of the four policy objects are in `pkg/gate`. `PutApprovalDefault`
and `PutApprovalRule` are in `pkg/gate/config.go` (lines 266 and 378).
`PutGate` and `PutAccessLimit` are in `pkg/gate/config_objects.go` (lines 85
and 206). `checkApprovers` in `pkg/gate/approvers_check.go` (line 40) resolves
group names to IDs. It checks the approver count and reads no trust. The gate
and access limit save paths parse their group IDs with
`cedargo.GateGroupDirections` and `cedargo.LimitGroupDirections`.

`ApplyGroupClaims` in `internal/store/groupclaims/groupclaims.go` (line 283)
is the one function that adds or removes a member for an identity provider. It
checks the closed switch, the protection and the cover of the reach. It reads
no policy. The trust write is `SetGroupTrust` in `pkg/principal/grouptrust.go`.
`ClearGroupTrust` (line 159) clears the flag and keeps the members. The trust
route `PUT/DELETE /api/server/groups/{id}/trust` is in
`internal/api/server/grouptrust.go`. Today it answers `204`; decision 9 below
changes the `PUT` answer to `200` with the listed fields.

A group with a source other than `local` is directory-managed. `localGroup` in
each store refuses its membership changes with `principal.ErrManagedByDirectory`
(`pkg/principal/principal.go:68`; `internal/store/sqlite/principals.go:869`,
`internal/store/postgres/principals.go:788`; `pkg/principal/principaltest/grouptrust.go:205`).
The trust route also refuses it with `409` `principal.managed-by-directory`
(`docs/guides/group-trust-identity-provider.md:145`). A policy that named such
a group could not use `PUT /api/server/groups/{id}/trust`. So the rule does
not apply to a directory-managed group.

The group read is `GET /api/server/groups/{id}` with the action
`server:read-principals`. It shows `memberCount`, `protected`,
`protectedBy` and `identityProviderTrust`. It shows no count of members from
the identity provider and no policy that names the group. The member list is
`GET /api/server/groups/{id}/members` with the same action. It shows no
source and no review flag.

The draft before the owner decision made a group protected when a policy named
it. The owner rejected that rule on 31 December 2026. It lets a namespace
administrator stop the synchronization of a group for the whole installation.
This design applies the decision of ADR 479.

## Decisions

1. **One reader for the provider state of a group.** The rule is in a new
   internal package, `internal/policytrust`. It has one state type and one
   constructor. It decides whether a group is provider-managed, whether it is
   trusted, whether a policy names it, whether a save or an add is refused,
   whether a decision fails closed and whether a membership needs review.
   Every caller uses it: the four policy saves, the group mapping write, the
   group claims, SCIM, the trust read and write, the group read, the member
   list, the approval check and the gate and access limit evaluation. No caller
   compares a trust field or a membership source itself.
2. **A provider-managed group has source `local`.** A group mapping names it,
   or a current membership has the source `claim`, `ldap` or `scim`. A group
   with a source other than `local` is directory-managed. Its directory keeps the
   members. The trust route refuses it with `409`
   `principal.managed-by-directory`. A policy may name a directory-managed
   group without trust, and the reader says that the trust rule does not apply
   to it. Ordinary directory synchronization continues for it.
3. **A policy save refuses an untrusted provider-managed group before
   activation.** The four save paths collect the group IDs that the new object
   names. An approval rule or default names the groups in its approver list. A
   gate names the groups in its condition and its unless. An access limit names
   the groups in its policy clauses and its principal scope. The save passes
   all these IDs to CheckPolicyGroupSave and runs the check in
   its write transaction. When a named group is provider-managed, is not
   trusted and full sync is off, the save returns `policytrust.ErrGroupUntrusted`
   and stores nothing. An update that removes such a group from an object is
   allowed, because only the groups that the new object names are checked. The
   store locks each named group row in ascending ID order before the check, so
   the check and the write see one state. A read error refuses the save with
   `gate.ErrUnavailable`. A directory-managed group passes this check.
4. **The refusal names the action and gives the count only to an authorized
   admin.** The error message names the group and the action that helps:
   `PUT /api/server/groups/{id}/trust`, with `server:manage-sign-in`. The
   handler checks `server:read-principals` on the installation. A caller with
   that action sees the count of active members whose source is `claim`, `ldap`
   or `scim`. Another caller sees the same refusal without the count. The route
   wrapper writes the denied audit entry with the outcome `denied` and the
   reason code. No success entry is written, because nothing is stored.
5. **Both orders need trust.** A save refuses an untrusted provider-managed
   group (decision 3). A local group that a policy names can receive no
   provider addition until a site administrator trusts it. The membership
   function reads the policies that name the group and the trust in its write
   transaction. A SCIM change or a group claim that would add a member to such
   a group is refused with `group-claim:refuse-member`, and no membership row is
   written. A mapping write that names the group is refused before it stores
   the mapping. That refusal is a refusal of the mapping write, not
   `group-claim:refuse-member`, because it stores no membership. The mapping
   route does not exist yet (#621), so this change defines that rule and the
   task for #621. A person who already has the membership keeps the row. The
   local members stay. A refusal is for one group only: the sign-in and the
   other groups of the same call go on. So a namespace administrator cannot stop
   the synchronization of the installation by naming a group in a policy.
6. **Trust loss and legacy references fail closed.** The reader decides on the
   current rows, so a trust clear, full sync off, a restore or a restored
   backup needs no migration. When a policy names a provider-managed group
   that is not trusted and full sync is off:
   - The membership function refuses each new provider add to the group and
     writes `group-claim:refuse-member` with the outcome `denied`, the reason
     `the group is named by a policy without trust` and the first policy ref.
     The entry names the kind, the ID and the scope of the policy, and
     `namedByCount` with the number of policies. It runs before the add and
     does not replace the closed-switch or protected-group refusal.
   - Each existing membership of a provider source in the group is flagged for
     review. The flag is derived: the group read shows `reviewRequired: true`,
     `providerManaged: true` and `providerMembers`. The member list shows
     `reviewRequired: true` and the source on each provider membership. The
     flag clears when the group is trusted again or no policy names the group.
     No membership is removed by the flag.
   - A policy decision fails closed. The approval matcher does not count an
     approval from a member of the group. For an approval rule or an approval
     default that names the group, the approval requirement cannot be met. A
     gate that names the group returns the deny refusal, in each mode and at
     each decision point. An access limit that names the group forbids the
     action. The stored rule, gate or limit is not deleted, rewritten, skipped
     or weakened. A deny gate stays a deny gate and an access limit stays a
     forbid policy. The decision record names the group, the policy and the
     missing trust. A read error fails closed too. A directory-managed group is
     not affected.
   - A removal by the identity provider still runs. The existing rules still
     decide its result: ADR 70 decision 20 suspends a protected group while
     full sync is off and ends it while full sync is on. A group that is not
     protected ends the membership. The existing last-site-administrator
     refusal, break-glass membership rule and mass-removal alert apply
     unchanged. The audit entry adds the first policy that names the group and
     `namedByCount`. A failed read of the policies does not stop the removal;
     the entry then says that the server could not read the policies.
7. **Existing safeguards stay.** The new policy trust check only adds a
   refusal condition and the fail-closed behavior. It does not remove or replace
   any existing rule. In the membership function, the closed switch, the
   protected-group rule, the closed-group rule, the cover check of the group
   reach, the last-site-administrator guard and the break-glass rule keep their
   refusals and outcomes. A trusted group or full sync lifts only the protected
   rule and this policy check; the other checks still apply. A SCIM request
   still gets the SCIM error shape. A removal still follows the suspension and
   full-sync rules of ADR 70.
8. **Full sync keeps its safeguards.** The reader treats full sync as trust
   for each provider-managed group, as ADR 70 decision 17 says. The existing
   checks of the full sync change stay: site administrator, fresh
   authentication, audit entry, final removals, closed-group refusal and no
   change to a break-glass account. Turning full sync off makes each group
   without its own trust follow decision 6 at once. A directory-managed group
   keeps its own rules.
9. **Reads and the trust write show the effect.** `GET /api/server/groups/{id}`
   adds `providerManaged`, `providerMembers`, `reviewRequired`, `namedBy` and
   `namedByCount`. The member list adds `source` and `reviewRequired`. `PUT
   /api/server/groups/{id}/trust` changes from `204` with no body to `200` with
   `setBy`, `setAt`, `namedBy` and `namedByCount`. `DELETE` stays `204`.
   `setBy` and `setAt` are the existing `groupTrustResponse` fields for the
   stored trust. `namedBy` has at most
   100 entries and hides the ID and the scope of a policy that the caller
   cannot read, with `readable: false`. The list of groups gets none of these
   fields. A trust change keeps its action, fresh step and reach check, and the
   directory-managed refusal stays `409` `principal.managed-by-directory`.
   Its audit entry holds `namedByCount` when it is above 0. It holds
   `policyReviewRequired` on each change for a policy-named group: `false` on
   set, and on clear `true` when the group is provider-managed, not full sync
   and has a current provider membership, otherwise `false`. When the policy read
   fails, the trust write still runs and its entry says `policyRead:
   unavailable` without a count and without `policyReviewRequired`. A policy save that succeeds keeps its answer
   and its `ETag`.
10. **The check runs in the transaction of each write.** The store write
    methods of the four gate objects, a mapping write and the group claim
    transaction lock the group rows in ascending ID order and run the check in
    that transaction. A policy save, a trust change, a mapping write and a
    membership add or removal on one group run one after the other. The reads
    of the group state and of the policy names use the same transaction. A
    policy decision reads the state in one snapshot. The database tests cover
    each order of a save, a trust clear, a mapping write and a sync. For the
    local group race, if the save commits first the save succeeds and the later
    provider add is refused; if the provider add commits first the add succeeds
    and the later save is refused.
11. **No stored schema change.** The state is in existing rows: group trust,
    group mapping, membership source, policy group IDs and the full sync
    setting. The review flag is derived. No new column or table is needed.

## Structure

The rule is in `internal/policytrust`, not in a public SDK package. Its type
`Policy` has unexported fields. Only `New` makes a valid value, and it checks
the invariants: a group ID is present, the member counts are zero or more, the
named policy count is at least the list length, a directory-managed group has
no mapping, and a failed read produces no value. The zero value refuses each
save and add and reports `FailsClosed` as true. No caller receives the raw
fields. The save, add, review and decision checks are methods of this type.

`internal/policytrust` imports only the standard library, so `pkg/gate` can
import it without a cycle. The `gateleaf` depguard rule in `.golangci.yml`
adds `internal/policytrust` to its allowlist. `pkg/gate` declares the
transaction port and uses the same `policytrust.State`; it has no second state
type. The SQL stores and `pkg/dustpan` implement the port over the row locks
and reads of the transaction. `groupclaims.Applier` gets the policy reader
through its constructor and refuses a nil reader. A new required input on
`gate.ConfigServiceConfig` makes a service without the check fail closed. No
new exported SDK type is added: `pkg/access.LimitGroups` gains only its new
`NamedBy` method.

A rewrite of the call sites is not part of this change's code. The
implementation adds the reader first and moves each caller to it in one change
per layer, as the tasks list.

## Contract

`internal/policytrust`, new internal package (not part of the SDK surface):

```go
// internal/policytrust/policy.go:11
var ErrInvalid = errors.New("invalid provider policy state")
// internal/policytrust/policy.go:12
var ErrGroupUntrusted = errors.New("a provider-managed group is not trusted")

type PolicyRef struct{ Kind, ID, Scope string }

type State struct {
	GroupID, GroupName  string
	DirectoryManaged    bool
	Mapped              bool
	ProviderMembers     int64 // active members with source claim, ldap or scim
	ProviderMemberships int   // current provider memberships, active or suspended
	Trusted             bool
	FullSync            bool
	NamedBy             []PolicyRef
	NamedByTotal        int
}

// Policy has unexported fields. New returns ErrInvalid for an empty ID, a
// negative count, a total below the list length, or DirectoryManaged with
// Mapped. The zero value fails closed. New does not read a store; a caller
// that cannot read the state fails closed without calling it.
type Policy struct { /* unexported */ }

func New(state State) (Policy, error)
func (p Policy) AllowPolicySave() error
func (p Policy) AllowProviderAdd() error
func (p Policy) NeedReview() bool
func (p Policy) FailsClosed() bool
func (p Policy) ProviderManaged() bool
func (p Policy) ProviderMembers() int64
func (p Policy) NamedBy() ([]PolicyRef, int)

type UntrustedError struct {
	GroupID, GroupName string
	ProviderMembers    int64
	NamedBy            []PolicyRef
	NamedByTotal       int
	PolicySave         bool
}
func (e *UntrustedError) Error() string
func (e *UntrustedError) Unwrap() error // returns ErrGroupUntrusted
```

`ProviderManaged` is `!DirectoryManaged && (Mapped || ProviderMemberships >
0)`. `AllowPolicySave` returns `*UntrustedError` wrapping `ErrGroupUntrusted`
when the group is provider-managed (`!DirectoryManaged` and (`Mapped` or
`ProviderMemberships > 0`)), is not trusted and full sync is off. It returns
nil for a directory-managed group, a local group without provider management,
a trusted group and full sync. `AllowProviderAdd` returns `*UntrustedError`
wrapping `ErrGroupUntrusted` when the group is not directory-managed, is not
trusted, full sync is off and `NamedByTotal` is above 0. It returns nil for a
directory-managed group in this check, because the membership function refuses
a directory group earlier. `NeedReview` and `FailsClosed` are true for a valid
group that is provider-managed, is not trusted, full sync is off and
`NamedByTotal` is above 0. A zero value returns `ErrGroupUntrusted` from both
allow methods and `FailsClosed` true.

`pkg/access`, existing port `LimitGroups` (`pkg/access/limits.go:41`) and
existing `LimitRef` (`pkg/access/limits.go:27`) gain one method. The
conformance suite adds its cases before an adapter implements it:

```go
// NamedBy returns every policy object that names groupID, ordered by kind,
// scope and ID, and their full count.
NamedBy(ctx context.Context, groupID string) ([]LimitRef, int, error)
```

The `limitgroups` adapter converts each `access.LimitRef` to a
`policytrust.PolicyRef` at the package boundary. It reads no second source.

`pkg/gate`, new transaction port. It uses the same `policytrust.State` and has
no second state type:

```go
// PolicyGroupTx is the read view of the write transaction.
type PolicyGroupTx interface {
	LockPolicyGroups(ctx context.Context, ids []string) ([]policytrust.State, error)
}

// PolicyGroupCheck runs in the write transaction of a policy save, after the
// store locks the group rows in ascending ID order. A nil check refuses with
// ErrUnavailable.
type PolicyGroupCheck func(ctx context.Context, tx PolicyGroupTx) error

// CheckPolicyGroupSave builds the check from ids. An access limit contributes
// every group from LimitGroupDirections(l.Policy): the policy clauses and the
// principal scope. A gate contributes its condition and unless groups, and an
// approval rule or default its approver groups. Each state goes through
// policytrust.New and AllowPolicySave. A read error wraps gate.ErrUnavailable
// (pkg/gate/gate.go:88). An untrusted group returns
// policytrust.ErrGroupUntrusted.
func CheckPolicyGroupSave(ids []string) PolicyGroupCheck
```

The four store writes take a `PolicyGroupCheck` in the same transaction as the
object and its audit entry. They call it after locking each named group row in
ascending ID order, and before storing the object. A nil check or a nil port
refuses the save with `gate.ErrUnavailable` (`pkg/gate/gate.go:88`). A store
that cannot lock or read a group returns `gate.ErrUnavailable`. Existing
`sentinel` errors in the contract are `gate.ErrLimitGroupReach`
(`pkg/gate/gate.go:85`, unchanged), `gate.ErrInvalid` (`pkg/gate/gate.go:67`,
unchanged), and `principal.ErrManagedByDirectory`
(`pkg/principal/principal.go:68`, unchanged). The new `policytrust.ErrInvalid`
is `internal/policytrust/policy.go:11` and the new
`policytrust.ErrGroupUntrusted` is `internal/policytrust/policy.go:12`.

`#621` mapping write: the mapping store write path adds the same transaction
check before it stores a mapping, after its existing `localGroup` refusal. It
calls `policytrust.New` and `AllowProviderAdd` in the mapping transaction; a
nil check refuses. A refusal returns `policytrust.ErrGroupUntrusted` and no
mapping row. The mapping route (#621), not this change, maps that sentinel to
its HTTP answer and writes its own denial audit entry for the mapping object.
It does not write `group-claim:refuse-member`, which is for a membership add.

`pkg/principal`, group trust write: `SetGroupTrust` keeps its port signature.
It locks the group row, writes the trust and appends its audit entry in one
transaction. The store reads the policy names in its transaction for the audit
changes `namedByCount` and `policyReviewRequired`, defined in decision 9. A
failed policy read does not block a trust change; the entry adds `policyRead:
unavailable`, no count and no `policyReviewRequired`. A trust change of a directory-managed group keeps
its `409` `principal.managed-by-directory` refusal (`pkg/principal/principal.go:68`).

`internal/store/groupclaims`: the constructor takes the policy reader in
addition to the protected-group check. A nil reader refuses each add. The
transaction locks the group row, reads the state and runs `AllowProviderAdd`
before it calls `AddMember`. The policy add check runs after the closed switch,
the protected-group check and the already-member check, and before the cover
check. The existing closed and protected reasons stay first, and an existing
member gets no new refusal from this check. The removal path reads the policy refs for
its audit entry but never refuses the removal.

`PUT /api/server/groups/{id}/trust`, action `server:manage-sign-in` with a fresh
authentication as today: the answer changes from `204` with no body to `200`:

```json
{
  "setBy": "ann",
  "setAt": "2026-12-31T10:00:00Z",
  "namedBy": [
    {"kind": "approval rule", "readable": true, "id": "ops", "scope": "namespace:payments"},
    {"kind": "gate", "readable": false, "id": null, "scope": null}
  ],
  "namedByCount": 2
}
```

`DELETE` of the same path stays `204`. `GET /api/server/groups/{id}`, action
`server:read-principals`, gets these fields. The list of the groups does not get
`namedBy`.

```json
{
  "providerManaged": true,
  "providerMembers": 4,
  "reviewRequired": true,
  "namedBy": [
    {"kind": "approval rule", "readable": true, "id": "ops", "scope": "namespace:payments"}
  ],
  "namedByCount": 1
}
```

For a directory-managed group the read shows `providerManaged: false`,
`providerMembers` is the count of active members with source `claim`, `ldap`
or `scim`, and `reviewRequired` is false. `namedBy` has at most 100 entries and
`namedByCount` is the full count. `providerMembers` is the count of active
memberships with the source `claim`, `ldap` or `scim`. A member row in `GET
/api/server/groups/{id}/members` adds `source` and `reviewRequired`:

```json
{"addedAt": "2026-12-31T10:00:00Z", "principal": {}, "source": "claim", "reviewRequired": true}
```

The refusal of a policy save is `409` with the code `gate.group-untrusted` and
the error arguments `group` (the group ID) and `action`
(`server:manage-sign-in`). The message names the group, the route and the
action. A caller with `server:read-principals` gets the message with the count;
another caller gets the message without the count. A failed read is `503` with
the code `gate.unavailable` and the existing message.

```json
{
  "code": 409,
  "errorCode": "gate.group-untrusted",
  "errorArgs": {"group": "grp-0123", "action": "server:manage-sign-in"},
  "message": "the group \"platform\" is managed by the identity provider and is not trusted: a site administrator must set its trust with PUT /api/server/groups/grp-0123/trust as server:manage-sign-in; 4 synchronized members"
}
```

Without `server:read-principals`, the message ends after
`as server:manage-sign-in`. The save of an approval rule, an approval default,
a gate and an access limit keeps its success body, status codes and `ETag`. It
gets no `identityProviderGroups` field, because a provider-managed group
without trust is refused. A directory-managed group is not refused by this
check.

The new error code `gate.group-untrusted` is added to
`internal/errcode/catalog_gate.go`, its golden file and the error table of
`docs/reference/gate-config-api.md`.

The audit entries are:

- Policy save refusal: the existing route refusal entry, action
  `namespace:manage-gates` or `installation:manage-gates`, outcome `denied`,
  reason `gate.group-untrusted` and the group.
- Provider add refusal: `group-claim:refuse-member`, outcome `denied`, reason
  `the group is named by a policy without trust`, changes `limitKind`,
  `limitID`, `limitScope` and `namedByCount`.
- Provider removal: the existing `group-claim:remove-member` or
  `group-claim:suspend-member` entry, outcome `success`, with the first policy
  ref and `namedByCount`, or the reason `the server could not read the policies
  that name the group` when the read fails.
- Trust change (set and clear): the existing `server:manage-sign-in` entry with
  `trustedFromIdentityProvider` and `namedByCount` when the count is above 0.
  When the count is above 0 it adds `policyReviewRequired`: `false` on set;
  on clear `true` when the group is provider-managed, full sync is off and it
  has a provider membership, otherwise `false`. When the policy read fails it
  adds `policyRead: unavailable` and neither count nor `policyReviewRequired`.
- Mapping write refusal (#621): the mapping route's own denial entry with the
  mapping object and `policytrust.ErrGroupUntrusted`; it is not
  `group-claim:refuse-member`.
- Policy decision fail-closed: the existing gate or access limit refusal and
  decision record, with the group and the missing trust. No policy object
  changes.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Policy save service | Refuses each untrusted provider-managed group in the new object before it calls the store; a directory-managed group passes. | Save a rule, a default, a gate and an access limit through the service with an untrusted local provider group; nothing is stored. Save with a directory-managed group; the save is accepted. Remove the service check and a store check alone refuses; remove both and the service test fails. |
| Policy save store transaction | Locks the named groups in ascending ID order and repeats the check in the write transaction. | Save a rule directly in the store with an untrusted provider group; `ErrGroupUntrusted`, no row. Remove the transaction check and a concurrent trust clear admits the save. |
| Mapping write (#621) | Refuses a mapping that names a policy-named untrusted local group before the mapping row; its own audit, not a claim refusal. | Write a mapping to a local group that a rule names without trust; no mapping row, `ErrGroupUntrusted`. Remove the check and the mapping write test fails. |
| Membership function | Refuses each provider add while a policy names an untrusted local group; a nil reader and a read error refuse. | Call `ApplyGroupClaims` directly for a claim of a policy-named group; no membership row. Remove the check and the add test fails. Read failure test: no row. A closed group and a cover failure keep their reasons. |
| Group claim removal | Never refuses a removal for this rule; names the policy in the audit entry; existing suspension, last-admin and break-glass rules apply. | Remove a member from a policy-named untrusted group; the membership ends or suspends, and the entry names the policy. A policy read failure still removes the membership. A last-admin removal stays refused. |
| Decision evaluation | Fails closed for a stored policy that names an untrusted provider-managed group; a directory-managed group is not affected. | Seed a stored rule, gate and limit that name an untrusted provider group; approval is refused, the gate denies and the limit forbids. Remove the evaluation check and the stored deny rule allows. Seed a directory-managed group; the policy works. |
| Group read and answers | Show the synchronized count and policy names only with `server:read-principals`; hide unreadable policy ID and scope. | A caller without `server:read-principals` gets no count and no policy ID. A caller without read access to a policy gets `readable: false` and no ID. |
| Trust route | Needs the action, a fresh step and a reach that covers the group, as today; directory-managed group stays `409`. | A namespace administrator sets trust and gets `403`. A trust set on a directory-managed group gets `409 principal.managed-by-directory`. |
| Trust audit | Set and clear add the policy count and review flag consistently. | Set trust on a named group; `policyReviewRequired` false and `namedByCount` set. Clear trust with provider members; `policyReviewRequired` true. A failed policy read writes `policyRead: unavailable` and does not block the change. |
| Review flag | Marks each provider membership of an untrusted policy group for review and clears it on trust. | Clear trust on a group with two provider members; both rows show `reviewRequired`; the members stay. Restore trust; the flag clears. |
| Existing membership safeguards | Closed, protected, cover, last-site-administrator and break-glass rules are unchanged by the new policy check. | A trusted policy-named closed group still refuses the add with the closed reason. A trusted policy-named group that does not cover the member still refuses. The last site administrator stays. A break-glass membership stays. |
| Full sync | Counts as trust for each provider-managed group and keeps the fresh step, audit, closed-group and break-glass rules. | Turn full sync on; the save, add and evaluation pass. Turn it off; the trust-loss state follows. Change full sync with a stale step gets the fresh-step refusal. A closed group still refuses under full sync. |

## Risks

- A provider-managed group that a policy names can no longer receive provider
  members until a site administrator trusts it. This is the intended cost of
  ordering B. The refusal is per group, and the sync of other groups continues.
- A stored policy with an untrusted provider-managed group fails closed. This
  can deny approvals and changes until somebody trusts the group or changes
  the policy. The deny rule is kept on purpose.
- A directory-managed group does not need trust. Its directory keeps its
  members. The trust route has no action for it and stays `409`.
- The policy save, trust write, mapping write and membership sync take the
  group row lock. A save that names many groups locks them in ID order, so two
  saves cannot deadlock. The tests measure the lock order on both stores.
