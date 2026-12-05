## Context

The allowlist check is security code on the request path of console sign-in and access token use. Main checks the installation list before the credential and the namespace list after authentication. This part makes the setting the one switch and adds the tests that lock the deny rules of main. The other parts of the split are in the proposal.

## Decisions

1. **One function answers "are the lists on".** The checker, the gate and the key reads call `listsEnabled`. The setting `ipAllowlist.enabled` alone turns the lists on, and the option `--ip-allowlists` stays as a static lock (owner decision 9, ADR 219 decisions 1 and 3). The static lock is the file key `ipAllowlist.enabled`. A flag that is not set locks nothing. A lock shows `locked: true` and `source: static` in the settings resource. A lock to off writes a WARN log line and an `@server` audit entry at each start (ADR 219 decision 4). A wrapper of the port that hides the switch is rejected: it makes the rule invisible.
2. **The gate is always built.** Its field `Enabled` is `func(context.Context) (bool, error)`. `NewGate` refuses a nil `Enabled`, so a gate with no switch cannot exist (structure over check). A read error denies, writes the denial to the audit log and fails closed. The branch stays a guard, because an unreadable store is outside the type. It has a mutation test.
3. **Two enforcement points, one rule: deny when any opted-in list denies.** The installation list runs in `admit` before the credential. The namespace list runs in `ipallow.Gate` after authentication, because the object is known only there. The checker slot for a namespace list stays unused here. `TestDenyAnyListDenies` becomes a table through the HTTP handler, so the rule is tested where it holds.
4. **The refresh path needs no new code.** `allowlistRequest` matches the refresh cookie (`pkg/dustpan/ipallow.go:249`). A test fails when `session.RefreshCookie` leaves that `case`.
5. **The admin access report does not exist.** This part writes the WARN line and the `@server` entry. The report lists the lock when the change that builds it lands.

## Contract

| Item | Value |
| --- | --- |
| `ipallow.Gate.Enabled` | `func(context.Context) (bool, error)`; an error denies (fail closed). |
| `ipallow.NewGate` | NEW in `pkg/ipallow/gate.go`; returns an error for a nil `Enabled`. |
| `listsEnabled` | NEW in `pkg/dustpan/ipallow.go`; `(bool, error)`. |
| `WithIPAllowlists(on bool)` | Sets the static lock to `on`. A start without the call has no lock. |
| Option `--ip-allowlists` | Unset: no lock. `=false`: locked off. `=true`: locked on. File key `ipAllowlist.enabled`. |

## Risks

- A wrong client address behind a proxy blocks valid users.
- A lock to off hides the feature from an administrator who did not read the log. The WARN line, the `@server` entry and `locked: true` show it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | A stored list that does not decode denies. | Store `not-a-cidr` straight in the row and check 403. |
| service | The gate denies when the switch read fails. | `TestGateDeniesWhenSwitchUnreadable`: a switch read that fails gives denial and an audit entry. |
| service | The checker denies when any opted-in list denies. | Address in the namespace list but outside the installation list gives scope `installation`, and the reverse gives scope `namespace`. |
| HTTP handler | The installation list answers 403 before the credential is read. | Send a valid token from a denied address and check 403. |
| HTTP handler | The refresh route checks the list. | Send the refresh cookie only from a denied address and check 403 and no new cookie. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| request | The database does not answer when the switch is read. | Retry the request. | The gate denies and writes the denial to the audit log. |
| server start | The static lock turns the switch off. | Remove the option and restart. | The WARN line and the `@server` entry record the lock. |
