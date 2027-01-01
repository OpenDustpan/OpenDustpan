# Pass a gate in error with a break-glass

This guide shows how to write state one time through a gate that is in error.
A gate in error could not evaluate its condition. The server then refuses the
write with the code `gate.rule-failed`, because it does not know the answer of
the gate. When the policy engine does not answer, the server refuses the write
with the code `gate.unavailable`. Each gate that needed the engine is then in
error too.

The best way out is to correct the gate and to write again. Use a break-glass only
when the write cannot wait for that. A break-glass passes gates in error only.
It does not pass a gate that denies the write, a gate that needs an approval,
an access limit or a manual lock.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## What you need

- A console session with a fresh sign-in. The window is the setting
  `freshAuthSeconds`. The server always asks for it, also when
  `freshAuthEnabled` is `false`. An access token, an agent and a service cannot
  get a pass. With `freshAuthSeconds` set to `0`, the server refuses each
  request for a pass, also just after a sign-in.
- The action `namespace:break-gate-error` on the namespace. Of the
  built-in roles, only `gate-breaker` holds it. The site administrator does not.
- The action `installation:break-gate-error` on the installation too, when a
  final gate of the installation is in error. Of the built-in roles, only
  `installation-gate-breaker` holds it.
- A client that can send a request header with its state write. The OpenTofu
  `http` backend can. The `cloud` block of OpenTofu and the Pulumi CLI cannot.

### Give a person the action

A site administrator gives the action with a built-in role:

| Role | Grant it on | It lets a person |
| --- | --- | --- |
| `gate-breaker` | A namespace | Ask for a pass for the gates in error of a change in the namespace |
| `installation-gate-breaker` | The installation | With `gate-breaker`, ask for a pass that also covers a final gate of the installation in error |

Each other built-in role leaves the two actions out. So an administrator does
not have the pass until somebody gives it. A site administrator holds
`installation:grant-gate-breaker`. That action allows the grant and the revoke
of the two roles, and it is not a pass.

Grant `gate-breaker` on the namespace:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- -H "Content-Type: application/json" \
  -d '{"subject":"principal:'"$PRINCIPAL"'","role":"gate-breaker"}' \
  "$SERVER/api/server/namespaces/acme/grants"
```

With [`freshAuthEnabled`](approval-rules.md#the-setting-freshauthenabled) on,
the server refuses this command with `403` `mfa.fresh-step-required`, because an
access token has no fresh sign-in. A site administrator then sends the same
request from a console session, after a fresh sign-in.

A site administrator can give the role to themself. The audit entry of that
grant has the change `selfGrant` with the value `true`, and the
[access review](access-review.md) shows `selfGranted` for the row.

While a person or a service principal holds one of the two roles, a site
administrator without that role cannot act for it. The server refuses a password
reset or an unlock of that person, and a new token of that service principal.
An administrator of a namespace can still make a token for a service principal of
that namespace. Such a token cannot ask for a pass.
The answer names the ID of the grant to revoke first. With two grants of the same
action, the next answer names the second one. A grant of a group gives the action
to each member. To take it from one person only, end the membership of that person.

Grant the role to a person, not to a group. The identity provider can add members
to a group with `gate-breaker`, and then the provider decides who holds the pass.
If you must use a group,
[close it to the identity provider](principals-and-groups.md#close-a-group-to-the-identity-provider).

To take the action away, revoke the grant with the `id` from the answer:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X DELETE -H @- \
  "$SERVER/api/server/namespaces/acme/grants/$GRANT"
```

## Get a pass

The refusal of the write names a decision record. Its ID starts with `gdr-`. The
person who made the refused write asks for the pass:

| Request | Body |
| --- | --- |
| `POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass` | `{"reason":"incident 42: the gate text is broken"}` |

The reason is 1 to 500 characters with no control character. The request sends
the session cookie and the `X-Dustpan-CSRF` header, as the console does. The
answer is `201`:

```json
{
  "id": "bgp-a1b2c3d4e5f6g7h8i9j0",
  "record": "gdr-yzimt6xg4xkiu4ewx7ng",
  "unit": "opentofu:acme/network",
  "unitID": "ws-4f1c9d2e7a3b8056",
  "operationKind": "lock",
  "reason": "incident 42: the gate text is broken",
  "finalGates": false,
  "unansweredGates": false,
  "issuedAt": "2026-12-01T10:00:00Z",
  "expiresAt": "2026-12-01T10:15:00Z"
}
```

The request takes the optional header
[`Idempotency-Key`](../reference/gate-config-api.md#idempotency-key). If you send
the same request with the same key again, the server makes no second pass. It
answers `409` with the code `request.idempotency-key-replayed-secret`, and it does
not show the first pass again. If you lost the first answer, send the request with a
new key to get another pass. The lost pass ends after 15 minutes, and only you can
use it.

The pass is for one write or one lock, in 15 minutes, by the same person, of the same stack
or workspace and with the same operation kind. The operation kind of `tofu plan`
and `tofu apply` is `lock`, because the gates check the lock.

A pass covers one write of that kind, whatever its content.

One refused write gives one pass, also when the pass was never used. A refusal of
more than 24 hours ago gives no pass. In both cases, try the write again. If the
gate is still in error, the new refusal names a new decision record. Ask for a
pass with that record. After a restore of a backup, a refusal of the last 24 hours
can give one more pass, because a backup holds no passes.

### When the policy engine does not answer

The server then cannot know whether a gate would deny the write. So look at each
gate in the decision record before you ask for a pass. In the record,
`unanswered` is `true` for each gate that nobody evaluated.

- `unansweredGates` in the answer is `true` when the refused write had such a
  gate. Only this pass lets a write through a gate that nobody evaluated.
- A gate that has an answer keeps it. A gate that denies the write still denies
  it.
- When you got the pass for a gate with a broken text, and the engine stops
  before you write, the server refuses the write. Ask for a new pass with the
  decision record of that refusal.
- A pass with `unansweredGates` covers each gate that nobody evaluates at the
  time of the write. This can be more gates than the refused write had. The
  decision record of the write names all of them.
- No pass helps when the engine gives an answer that the server cannot trust, for
  example one with a bad signature.

## Write with the pass

Send the ID in the header `X-Dustpan-Break-Glass-Pass`. For the OpenTofu `http`
backend, add `headers` to the backend configuration:

```hcl
terraform {
  backend "http" {
    address        = "https://dustpan.example.com/tofu/state/acme/network"
    lock_address   = "https://dustpan.example.com/tofu/state/acme/network"
    unlock_address = "https://dustpan.example.com/tofu/state/acme/network"
    headers = {
      "X-Dustpan-Break-Glass-Pass" = "bgp-a1b2c3d4e5f6g7h8i9j0"
    }
  }
}
```

Then run:

```text
tofu init -reconfigure
tofu apply
```

The first request that a gate in error stops uses the pass. For `tofu apply`
that request is the lock. The apply then writes its state under that lock, and
the gates do not run again for it. So a pass that a lock used holds for each state
write under that lock, until the unlock, also after the 15 minutes. If another run holds the lock, the pass can be
used and the apply still fails. Then wait for the unlock and try the write again
with no pass. Ask for a new pass with the decision record of the new refusal. A
request on a locked workspace makes no new record. A second lock with the
same pass gets the refusal again. `tofu plan` takes the lock too, so it
also uses the pass. Delete `headers` after the write, and correct the gate.

A write that no gate in error stops does not use the pass.

The server checks the action again when the write uses the pass. If an
administrator took the role away after the issue, the server refuses the write and
does not use the pass. The access token of the CLI must hold the action too.

## What the server records

- The issue of a pass writes an audit entry with the kind `override` and the
  action `namespace:break-gate-error`. The entry names the person, the reason,
  the pass, the decision record, the operation kind and each gate in error.
  `gates.unanswered` names the gates that nobody evaluated.
- The use of a pass writes a second entry of the same kind, and a decision
  record that names the pass. The use, the entry and the record are one
  transaction.
- A write with a pass that is used, expired, of another write or of another
  person writes an audit entry with the outcome `denied`. Its reason says that
  the break-glass pass was refused.
- A refused request for a pass writes an audit entry with the outcome `denied`.

## Errors

| Status | Code | Cause | What to do |
| --- | --- | --- | --- |
| 401 | `mfa.fresh-step-required` | The sign-in of the session is too old. | Sign in again. `reauthenticate` in the body is the path. |
| 403 | `mfa.fresh-step-required` | The request has no console session of a person. | Sign in to the console. |
| 403 | `access.denied` | An action is missing. | Ask for a role with the action that the message names. |
| 404 | `gate.not-found` | No refused state write that you made has this record ID. | Take the ID from your own refusal. |
| 409 | `gate.not-in-error` | Gates in error are not the only reason of the refusal. For example, a gate denied the write or needs an approval, or the answer of the engine was not trusted. | Read the [decision record](decision-records.md). |
| 409 | `gate.pass-issued` | This refused write already gave a pass. | Try the write again, and use the decision record of the new refusal. |
| 409 | `gate.record-too-old` | The refusal is not of the last 24 hours. | Try the write again, and use the decision record of the new refusal. |
| 400 | `request.body-invalid` | The body is not one JSON object with `reason`. | Correct the body. |
| 413 | `request.body-too-large` | The body is larger than 8 KiB. | Make the reason shorter. |
| 422 | `gate.invalid` | The record ID or the reason is not valid. | Correct the value. |
| 503 | `gate.unavailable` | The store does not answer. | Check the server with `opendustpan health --listen <address>`. |

## Limits of this version

- The pass is not bound to the content of the refused state. It also lets through
  another state of the same stack or workspace. For a write with no lock, each
  gate that is not in error evaluates that state. When a lock used the pass, no
  gate evaluates the state that the run writes under that lock.
- The routes of the inventory API that restore and purge a stack or workspace do
  not read the header.
