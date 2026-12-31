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
`internal/api/server/grouptrust.go`. It answers `204`.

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

1. **One reader for the provider state of a group.** One unexported type in
   `pkg/access` decides whether a group is provider-managed, whether it is
   trusted, whether a policy names it, whether a save or an add is refused,
   whether a decision fails closed and whether a membership needs review. Every
   caller uses it: the four policy saves, the group claims, SCIM, the trust
   read and write, the group read, the member list, the approval check and the
   gate and access limit evaluation. No caller compares a trust field or a
   membership source itself. The port in `pkg/gate` and the read in
   `internal/store/groupclaims` both call the reader.
2. **A policy save refuses an untrusted provider-managed group before
   activation.** The four save paths collect the group IDs that the new object
   names. An approval rule or default names the groups in its approver list. A
   gate names the groups in its condition and its unless. An access limit names
   the groups in its policy and its principal scope. The save runs the check in
   its write transaction. When a named group is provider-managed, is not
   trusted and full sync is off, the save returns `gate.ErrGroupUntrusted` and
   stores nothing. An update that removes such a group from an object is
   allowed, because only the groups that the new object names are checked. The
   store locks each named group row in ascending ID order before the check, so
   the check and the write see one state. A read error refuses the save with
   `gate.ErrUnavailable`.
3. **The refusal names the action and gives the count only to an authorized
   admin.** The error message names the group and the action that helps:
   `PUT /api/server/groups/{id}/trust`, with `server:manage-sign-in`. The
   handler checks `server:read-principals` on the installation. A caller with
   that action sees the count of active members whose source is `claim`, `ldap`
   or `scim`. Another caller sees the same refusal without the count. The route
   wrapper writes the denied audit entry with the outcome `denied` and the
   reason code. No success entry is written, because nothing is stored.
4. **Both orders need trust.** A save refuses an untrusted provider-managed
   group (decision 2). A local group that a policy names can receive no
   provider add until a site administrator trusts it. The membership function
   reads the policies that name the group and the trust in its write
   transaction. A mapping, a SCIM change or a group claim that would add a
   member to such a group is refused with `group-claim:refuse-member`, and no
   membership row is written. A person who already has the membership gets no
   second refusal from this check. The local members stay. A refusal is for
   one group only: the sign-in and the other groups of the same call go on. So
   a namespace administrator cannot stop the synchronization of the
   installation by naming a group in a policy.
5. **Trust loss and legacy references fail closed.** The reader decides on the
   current rows, so a trust clear, full sync off, a restore or a restored
   backup needs no migration. When a policy names a provider-managed group
   that is not trusted and full sync is off:
   - The membership function refuses each new provider add to the group and
     writes `group-claim:refuse-member` with the outcome `denied`, the reason
     `the group is named by a policy without trust` and the first policy ref.
     The entry names the kind, the ID and the scope of the policy, and
     `namedByCount` with the number of policies. It runs before the add.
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
     missing trust. A read error fails closed too.
   - A removal by the identity provider still runs. A protected group follows
     ADR 70 decision 20: the membership is suspended while full sync is off and
     ended while full sync is on. A group that is not protected ends the
     membership. The audit entry names the first policy that names the group and
     `namedByCount`. A failed read of the policies does not stop the removal;
     the entry then says that the server could not read the policies.
6. **Full sync keeps its safeguards.** The reader treats full sync as trust
   for each group, as ADR 70 decision 17 says. The existing checks of the full
   sync change stay: site administrator, fresh authentication, audit entry,
   final removals and no change to a break-glass account. Turning full sync off
   makes each group without its own trust follow decision 5 at once.
7. **Reads and trust write show the effect.** `GET /api/server/groups/{id}`
   adds `providerManaged`, `providerMembers`, `reviewRequired`, `namedBy` and
   `namedByCount`. The member list adds `source` and `reviewRequired`. `PUT
   /api/server/groups/{id}/trust` changes from `204` with no body to `200` with
   `namedBy`. `DELETE` stays `204`. `namedBy` has at most 100 entries and hides
   the ID and the scope of a policy that the caller cannot read, with
   `readable: false`. The list of groups gets none of these fields. A trust
   change keeps its action, fresh step and reach check. Its audit entry adds
   `policyReviewRequired` and `namedByCount` when the change can affect a
   policy. A policy save that succeeds keeps its answer and its `ETag`.
8. **The check runs in the transaction of each write.** The store write methods
   of the four gate objects and the group claim transaction lock the group rows
   in ascending ID order and run the check in that transaction. A policy save, a
   trust change and a membership add or removal on one group run one after the
   other. The reads of the group state and of the policy names use the same
   transaction. A policy decision reads the state in one snapshot. The database
   tests cover each order of a save, a trust clear and a sync.
9. **No stored schema change.** The state is in existing rows: group trust,
   group mapping, membership source, policy group IDs and the full sync
   setting. The review flag is derived. No new column or table is needed.

## Structure

The rule is in one unexported type, `providerPolicy`, in `pkg/access`. Its
fields are unexported. Only `newProviderPolicy` makes a value, and it checks the
invariants: a group ID is present, the member count is zero or more, the named
policy count matches the list and a read error makes a value that fails closed.
A zero value refuses each save and add and reports `FailsClosed` and
`NeedReview` as true. No caller receives the raw fields. The save, add, review
and decision checks are methods of this type.

The gate package is a leaf of the domain graph, so it declares a small port for
the reader. The SQL stores and `pkg/dustpan` implement the port over the row
locks and reads of the transaction. `groupclaims.Applier` gets the reader
through its constructor and refuses a nil reader. A new required input on
`gate.ConfigServiceConfig` makes a service without the check fail closed. No
golangci setting is needed for the rule: unexported fields and the constructor
stop a caller from constructing a permissive value. The existing depguard rule
`gateleaf` keeps the gate package free of store imports.

A rewrite of the call sites is not part of this change's code. The implementation
adds the reader first and moves each caller to it in one change per layer, as
the tasks list.

## Contract

`pkg/access`, new reader types and sentinel:

```go
// ErrProviderGroupUntrusted reports a policy reference or a new provider add
// for a provider-managed group without trust.
var ErrProviderGroupUntrusted = errors.New("a provider-managed group is not trusted")

// LimitGroups gains a method that returns every policy that names the group.
// The conformance suite adds its cases before an adapter implements it.
type LimitGroups interface {
	LimitLiftedBy(ctx context.Context, groupID, newName string, change principal.GroupChange) (LimitRef, bool, error)
	NamedBy(ctx context.Context, groupID string) ([]LimitRef, int, error)
}

type ProviderPolicyState struct {
	GroupID, GroupName string
	DirectoryManaged   bool
	Mapped             bool
	ProviderMembers    int64
	Trusted            bool
	FullSync           bool
	NamedBy            []LimitRef
	NamedByTotal       int
}

// ProviderPolicy has unexported fields. NewProviderPolicy returns ErrInvalid
// for an empty ID, a negative count or an inconsistent name list. The zero
// value fails closed. A failed read gives a value whose methods fail closed.
type ProviderPolicy struct { /* unexported */ }

func NewProviderPolicy(state ProviderPolicyState) (ProviderPolicy, error)
func (p ProviderPolicy) AllowPolicySave() error
func (p ProviderPolicy) AllowProviderAdd() error
func (p ProviderPolicy) NeedReview() bool
func (p ProviderPolicy) FailsClosed() bool
func (p ProviderPolicy) ProviderMembers() int64
func (p ProviderPolicy) NamedBy() []LimitRef
```

`AllowPolicySave` returns an error that wraps `ErrProviderGroupUntrusted` and
holds the group ID, the group name, the member count and the policy refs when
the group is provider-managed (`DirectoryManaged` or `Mapped` or
`ProviderMembers` above 0), is not trusted and full sync is off. A caller that
wants the count checks `server:read-principals` first. `AllowProviderAdd`
returns the same sentinel when `NamedByTotal` is above 0, the group is not
trusted and full sync is off. `NeedReview` and `FailsClosed` are true when the
group is provider-managed, is not trusted, full sync is off and `NamedByTotal`
is above 0.

`pkg/gate`, new save check port:

```go
// PolicyGroupCheck runs in the write transaction of a policy save, after the
// store locks the group rows in ascending ID order. It returns
// gate.ErrGroupUntrusted or gate.ErrUnavailable, or nil.
type PolicyGroupCheck func(ctx context.Context, tx PolicyGroupTx) error

// PolicyGroupTx is the read view of the write transaction. The store gives it.
type PolicyGroupTx interface {
	LockPolicyGroups(ctx context.Context, ids []string) ([]ProviderGroupState, error)
}

type ProviderGroupState struct {
	GroupID, GroupName   string
	DirectoryManaged     bool
	Mapped               bool
	ProviderMembers      int64
	Trusted              bool
	FullSync             bool
	NamedBy              []PolicyRef
	NamedByTotal         int
}

type PolicyRef struct{ Kind, ID, Scope string }
```

`pkg/gate`, new sentinel:

```go
// ErrGroupUntrusted reports a policy save that names a provider-managed group
// without trust. It maps to 409 with the code gate.group-untrusted.
var ErrGroupUntrusted = errors.New("the policy names a provider-managed group without trust")
```

The four store writes take a `PolicyGroupCheck` in the same transaction as the
object and its audit entry. They call it after locking each named group row in
ascending ID order, and before storing the object. A nil check or a nil port
refuses the save with `gate.ErrUnavailable`. A store that cannot lock or read a
group returns `gate.ErrUnavailable`.

`pkg/principal`, group trust write and reads: `SetGroupTrust` keeps its port
signature. It locks the group row, writes the trust and appends its audit entry
in one transaction. The store reads the policy names through the reader for the
new audit changes `policyReviewRequired` and `namedByCount`. A failed policy
read does not block a trust change; the entry then says `unavailable`.

`internal/store/groupclaims`: the constructor takes the policy reader in
addition to the protected-group check. A nil reader refuses each add. The
transaction locks the group row, reads the state and runs
`AllowProviderAdd` before it calls `AddMember`. The removal path reads the
policy refs for its audit entry but never refuses the removal.

`PUT /api/server/groups/{id}/trust`, action `server:manage-sign-in` with a fresh
authentication as today: the answer changes from `204` with no body to `200`:

```json
{
  "namedBy": [
    {"kind": "approval rule", "readable": true, "id": "ops", "scope": "namespace:payments"},
    {"kind": "gate", "readable": false, "id": null, "scope": null}
  ]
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

`namedBy` has at most 100 entries and `namedByCount` is the full count.
`providerMembers` is the count of active memberships with the source `claim`,
`ldap` or `scim`. A member row in `GET /api/server/groups/{id}/members` adds
`source` and `reviewRequired`:

```json
{"addedAt": "2026-12-31T10:00:00Z", "principal": {}, "source": "claim", "reviewRequired": true}
```

The refusal of a policy save is `409` with the code `gate.group-untrusted` and
the error arguments `group` (the group ID) and `action`
(`server:manage-sign-in`). The message names the group, the route and the
action. A caller with `server:read-principals` gets this message; another
caller gets the part before the count. A failed read is `503` with the code
`gate.unavailable` and the existing message.

```json
{
  "code": 409,
  "errorCode": "gate.group-untrusted",
  "errorArgs": {"group": "grp-0123", "action": "server:manage-sign-in"},
  "message": "the group \"platform\" is managed by the identity provider and is not trusted: a site administrator must set its trust with PUT /api/server/groups/grp-0123/trust; 4 synchronized members"
}
```

The save of an approval rule, an approval default, a gate and an access limit
keeps its success body, status codes and `ETag`. It gets no
`identityProviderGroups` field, because a provider-managed group without trust
is refused.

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
- Trust change: the existing `server:manage-sign-in` entry with
  `trustedFromIdentityProvider`; when a policy review is required, it adds
  `policyReviewRequired: true` and `namedByCount`.
- Policy decision fail-closed: the existing gate or access limit refusal and
  decision record, with the group and the missing trust. No policy object
  changes.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Policy save service | Refuses each untrusted provider-managed group in the new object before it calls the store. | Save a rule, a default, a gate and an access limit through the service with an untrusted provider group; nothing is stored. Remove the service check and a store check alone refuses; remove both and the service test fails. |
| Policy save store transaction | Locks the named groups in ascending ID order and repeats the check in the write transaction. | Save a rule directly in the store with an untrusted provider group; `ErrGroupUntrusted`, no row. Remove the transaction check and a concurrent trust clear admits the save. |
| Membership function | Refuses each provider add while a policy names an untrusted group; a nil reader and a read error refuse. | Call `ApplyGroupClaims` directly for a claim of a policy-named group; no membership row. Remove the check and the add test fails. Read failure test: no row. |
| Group claim removal | Never refuses a removal; names the policy in the audit entry. | Remove a member from a policy-named untrusted group; the membership ends or suspends, and the entry names the policy. A policy read failure still removes the membership. |
| Decision evaluation | Fails closed for a stored policy that names an untrusted provider-managed group. | Seed a stored rule, gate and limit that name an untrusted provider group; approval is refused, the gate denies and the limit forbids. Remove the evaluation check and the stored deny rule allows. |
| Group read and answers | Show the synchronized count and policy names only with `server:read-principals`; hide unreadable policy ID and scope. | A caller without `server:read-principals` gets no count and no policy ID. A caller without read access to a policy gets `readable: false` and no ID. |
| Trust route | Needs the action, a fresh step and a reach that covers the group, as today. | A namespace administrator sets trust and gets `403`. |
| Review flag | Marks each provider membership of an untrusted policy group for review and clears it on trust. | Clear trust on a group with two provider members; both rows show `reviewRequired`; the members stay. Restore trust; the flag clears. |
| Full sync | Counts as trust for each group and keeps the fresh step, audit and break-glass rules. | Turn full sync on; the save, add and evaluation pass. Turn it off; the trust-loss state follows. Change full sync with a stale step gets the fresh-step refusal. |

## Risks

- A group that a policy names can no longer receive provider members until a
  site administrator trusts it. This is the intended cost of ordering B. The
  refusal is per group, and the sync of other groups continues.
- A stored policy with an untrusted provider group fails closed. This can deny
  approvals and changes until somebody trusts the group or changes the policy.
  The deny rule is kept on purpose.
- The policy save, trust write and membership sync take the group row lock. A
  save that names many groups locks them in ID order, so two saves cannot
  deadlock. The tests measure the lock order on both stores.
