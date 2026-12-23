## Context

`ApplyGroupClaims` in `internal/store/groupclaims/groupclaims.go` is the one
function that adds a member for an identity provider. It checks that the group is
live, the closed switch, the protection and the cover of the reach. The guard of an add by
hand is `access.LimitGroups` in `pkg/access/limits.go`, and
`pkg/gate/limitgroups/limitgroups.go` implements it.

This design is for the answer "yes" to the open question of the proposal. The
answer "no" removes decisions 1 to 4.

## Decisions

1. **The same reader for a person and for a claim.** The membership function
   asks `access.LimitGroups` with the change "add a member". A second list of
   rules in the claim path can become different from the first one.
2. **The trust lifts the check.** The order of the checks in an add is: live group,
   closed switch, protection or rule, current membership, cover of the reach. The trust
   lifts the protection and the rule. It never lifts the closed switch or the
   cover.
3. **A failed read refuses.** The entry then says that the server could not read
   the rules. The sign-in goes on.
4. **The read runs only for a new membership.** A person who is a member already
   gets no refusal from this check. So a rule costs a sign-in one read only when
   the claims name a group that the person is not in.
5. **A removal runs and its entry names the limit.** The function asks the same
   reader with the change "remove a member". A result adds the kind, the ID and
   the scope of the limit to the entry. An error adds the text that the server
   could not read the limits. It never stops the removal.
6. **The answers show the effect.** A caller who cannot read a rule sees its kind
   and `readable: false`, with no ID and no scope. The answer of a save gives
   a count and no names, because the caller may not read the group. The save
   already tells such a caller how many people can approve.
7. **Full sync comes first.** When the setting exists, it counts as the trust of
   each group. It is one input of the function, not a second path.

## Structure

The membership function gets the reader through its constructor, and the
constructor refuses a nil reader. SCIM and the sign-in then cannot make a
membership function without the check. No structure removes the check itself:
the rule and the membership are two rows that two people write in any order. So
each guard has a removal test.

The save of a rule and the add of a member can run at the same time. The add
reads the rules in its transaction after it locks the group row, and the save
locks the rows of the groups that it names. The two then run one after the
other. Either the add sees the rule, or the count of the save includes the new
member.

## Contract

`internal/store/groupclaims`: the constructor takes one more input. It returns an
error for a nil value.

```go
// Limits is access.LimitGroups.
LimitLiftedBy(
	ctx context.Context, groupID, newName string, change principal.GroupChange,
) (access.LimitRef, bool, error)
```

Reasons of the entry `group-claim:refuse-member`:

- `<kind> names the group`, with the fields `limitKind`, `limitID` and
  `limitScope`. The kind is `approval rule`, `approval default`, `gate` or
  `access limit`.
- `the server could not read the rules that name the group`.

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
`server:read-principals`, gets the same field `namedBy`. The list of the groups
does not get it. `namedBy` has at most 100 entries, and `namedByCount` is the
full count.

The answer of the save of an approval rule, an approval default, a gate and an
access limit gets one field. It is an empty list when the provider fills no
group of the object. The `ETag` and the status codes stay.

```json
{
  "identityProviderGroups": [
    {"id": "grp-0123", "name": "platform", "trusted": false, "providerMembers": 4}
  ]
}
```

A group is in the list when a mapping names it, or when it has a member that an
identity provider added. `providerMembers` is the count of the active members
with the source `claim`, `ldap` or `scim`.

No stored schema changes. No new error code.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Membership function | Refuses the add when the reader names a rule and the group has no trust. | A mapper returns a group that an approval rule names. No row is written. |
| Membership function | Refuses the add when the reader fails. | The reader returns an error. No row is written. |
| Constructor | Refuses a nil reader. | A call with nil returns an error. |
| Trust route | Needs the action, a fresh step and a reach that covers the group, as today. | A namespace administrator sets the trust and gets 403. |
| Answers | Hide a rule that the caller cannot read. | A caller without the read action on the namespace gets `readable: false` and no ID. |

## Risks

- A namespace administrator who names a group in a rule stops new members from
  the provider for the whole installation. The answer of the save, the audit
  entry and the read of the group each say so.
- The check reads the rules of each scope. Decision 4 bounds how often.
