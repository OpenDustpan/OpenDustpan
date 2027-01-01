# Runner API

The runner API has two parts. A person or a client manages runner pools, join
tokens and runners with the management API. A runner uses the runner protocol
to join a pool, to claim work, and to keep its claims.

The server serves both parts only when the installation has a public URL. The
join challenge of a runner names that URL, without a trailing slash. A runner
must use the same text.

## The management API

The paths of the management API start with `/api/dustpan/v1/namespaces/{namespace}`. The
caller signs in as for the other APIs, with an access token or a console
session. A caller who cannot read the namespace gets 404. A caller who can read
it, but lacks the action of the route, gets 403.

| Method and path | Action | Answer |
| --- | --- | --- |
| `GET /runner-pools` | `namespace:read-runners` | The pools of the namespace |
| `POST /runner-pools` | `namespace:manage-runners` | A new pool |
| `GET /runner-pools/{pool}` | `namespace:read-runners` | One pool |
| `PATCH /runner-pools/{pool}` | `namespace:manage-runners` | The pool with the changed fields |
| `DELETE /runner-pools/{pool}` | `namespace:manage-runners` | No body |
| `GET /runner-pools/{pool}/proxy-settings` | `namespace:read-runners` | The effective proxy settings of the pool, with no credential |
| `PUT /runner-pools/{pool}/proxy-settings` | `namespace:manage-runners` | The saved proxy settings |
| `GET /runner-pools/{pool}/join-tokens` | `namespace:read-runners` | The join tokens, with no secret |
| `POST /runner-pools/{pool}/join-tokens` | `namespace:manage-runners` | A new join token, with its secret |
| `POST /runner-pools/{pool}/join-tokens/{id}/revoke` | `namespace:manage-runners` | No body |
| `GET /runner-pools/{pool}/runners` | `namespace:read-runners` | The runners of the pool that are not retired |
| `POST /runners/{runner}/drain` | `namespace:manage-runners` | No body |
| `POST /runners/{runner}/retire` | `namespace:manage-runners` | No body |

`{pool}` is the ID of the pool or its name. Each change writes one audit entry.

Errors have the body `{"code": 404, "message": "..."}`.

The source filter of a namespace has its own page: [Source filter API](source-filter-api.md).

### Pools

A pool belongs to one namespace. Its purpose is `jobs` or `sweeps`, and it
never changes. The body of `POST /runner-pools` has these fields:

| Field | Content |
| --- | --- |
| `name` | 1 to 63 lowercase letters, digits and `-` |
| `purpose` | `jobs` or `sweeps` |
| `lease` | The lease of a claim, in milliseconds, from 30 000 to 600 000. Zero takes 90 000. |
| `concurrency` | The phases that one runner runs at a time, from 1 to 64. Zero takes 1. |
| `isolation` | The isolation kinds that a runner may use. An empty list allows every kind but `process`. |
| `gitCredentials` | `mode` (`none`, `forge` or `custom`) and `helper`. Only the mode `custom` takes a `helper`: a bare name that starts with `git-credential-`, or a clean absolute path, of letters, digits and the characters `.` `_` `/` `-`. Another helper fails with 400. |

A field that is not valid gets 400 with the code `runner.invalid`. The message names the field and the rule. It never repeats the value that the caller sent.

`PATCH /runner-pools/{pool}` takes the same fields, and every field is optional. A
field that the body leaves out keeps its value. A `purpose` that differs from
the pool fails with 409. The answer is the pool, and the change writes one audit
entry that lists each field that changed. A runner that joined with an
isolation that the new settings refuse keeps its key, but claims nothing until
an administrator retires it or changes the pool again.

A namespace has at most 50 pools. `DELETE` fails with 409 while a phase or a
sweep that did not end names the pool.

A sweep runs on a pool of the namespace with the purpose `sweeps`. The host
identity of such a pool has no write access.

### Join tokens

`POST /runner-pools/{pool}/join-tokens` has an optional body `{"ttl": <milliseconds>}`.
A token lives 1 hour by default and at most 7 days. The answer holds the
secret in `token` and a `command` for the runner. The secret starts with
`dpj_`. The server shows it once and keeps only its SHA-256. A pool has at most
100 open join tokens. A join token is good for one join. A used token cannot be
revoked.

### Runners

An entry of the runner list has the fields `id`, `pool`, `name`, `kind`,
`isolation`, `network`, `labels`, `release`, `status`, `draining`, `keyIdentifier`, `keyExpires`,
`lastSeenAt` and `joinedAt`. The status is `online`, `offline`, `draining` or
`must-rejoin`. A runner with the status `must-rejoin` also has
`rejoinCommand`, with the URL, the pool and the name filled in.

The field `network` names the network that a step uses. The server gets it
from the isolation. The runner names its isolation at the join, and the server
cannot prove it. The values are:

- `host`: the network of the machine, for the isolation `process`. A step can
  reach the services on localhost, the local network, and the metadata service
  of a cloud machine.
- `separate`: a network of the sandbox or the pod, for `kubernetes`,
  `firecracker` and `gvisor`. This is not an egress limit. A step can also reach
  the local network and the metadata service, unless a firewall stops it.

A draining runner claims no new work. A retired runner authenticates nothing.
The retire ends its claims in the same transaction, and the next claim of each
operation takes it over.

## The runner protocol

The paths of the protocol start with `/runner/v1`. The runner opens every
connection, over HTTPS. The server never connects to a runner. The bodies are
JSON. Every request has the header `Dustpan-Release` with the release of the
sender. Every answer has it with the release of the server. A runner may be up
to two minor releases older than the server. A newer release gets 426 with the
code `version-ahead`, and an older one gets 426 with `version-unsupported`.
The answer `version-unsupported` has the range of releases that the server
accepts in the field `supported`, for example `1.6.x to 1.8.x`. The runner
shows a valid range in its error, `the server answered 426 version-unsupported,
and accepts the releases 1.6.x to 1.8.x`, before the message of the server, and
in the attribute `error.supported` of its log record.

The rules of a request body apply to each JSON body of `/runner/v1`. The body
is one JSON object and nothing after it, apart from whitespace. Each member
name of this page has the same letter case as in this page, and each member
occurs one time. The text is valid UTF-8. A body that breaks a rule gets 400
with the code `invalid`. The server does not run the requested operation.

The server ignores a member that it does not know, because a later release of
the runner or the launcher can send one. The server then writes one log line at
the level `debug` for each runner, or for the workspace of a claim. The line has
the number of the ignored members. It has no name and no value of one. A server
writes the line again after a restart. A body can have at most 256 unknown
members, with values of 64 KiB together. A body with more gets 400 with the code
`invalid`. The objects `stepUser` and `runAs` name
the user of a step, so they accept only the keys `uid` and `gid`.

A runner and a launcher also ignore a member of an answer that they do not know.
A new member that changes what a phase does raises the assignment version.

For join, rotate, heartbeat, poll, claim release, plan commit, finish and
credentials, a body that fails to decode also produces a denial in the
installation audit log. The reason is `invalid-body`. The entry names the
verified runner, or `unverified-runner` for join. It contains no request body.
The server limits repeated entries.

For join, rotate, heartbeat, poll, claim release and the workspace claim
routes (register, list and renew), the server reads the body before it
checks the proof or the token. A body that has more than 4 MiB, or that cannot
be read, produces a denial with the action `runner.body.refused`, the subject
`unverified-caller` and the reason `body-too-large` or `body-unreadable`. For
plan commit, finish and credentials, the session check records the same
refusal with the reason `body`.

A request on one of these paths, or on `/claims/{operation}/...`, that the
server refuses for its release or for the proof of the runner key also writes
one denial entry in the installation scope. The action is
`runner.request.refused`, and the reason is one of these codes:

| Reason | What the server refused | Subject of the entry |
| --- | --- | --- |
| `release` | no header `Dustpan-Release`, a release that does not parse, or a release outside the skew | `unverified-caller` |
| `proof-header` | the header `Dustpan-Proof` is missing or does not parse | `unverified-caller` |
| `runner-unknown` | no runner has the ID of the proof | `unverified-caller` |
| `proof-key` | the signature or the time of the proof | `unverified-caller` |
| `runner-retired` | the runner is retired | the runner ID |
| `key-expired` | the runner key is older than 30 days | the runner ID |
| `nonce-replay` | the server saw the nonce before | the runner ID |
| `proof-stale` | the proof is too old on the clock of the database | the runner ID |
| `runner-store` | the server could not read the runner or keep the nonce | `unverified-caller`, or the runner ID after the proof verified |

A join that the server refuses after the release check and the decode of the
body writes one entry with the action `runner.join.refused`. The subject is the
ID of the join token when the server knows the token, so you can revoke it, and
`unverified-runner` if not. The reason is one of these codes:

| Reason | What the server refused |
| --- | --- |
| `join-request` | a field of the join is not valid |
| `token-unknown` | the server does not know the token, or its pool is gone |
| `token-used`, `token-expired` | the token |
| `pool-mismatch` | the token is for another pool |
| `challenge` | the signature does not match the key |
| `runner-online` | a runner with this name is online |
| `limit` | the pool has no room for another runner |
| `namespace-not-home` | another installation holds the namespace |
| `join-store` | the server could not read or write the join |

A join with a refused release writes `runner.request.refused`, and a join with a
body that does not decode writes `runner.join.refused` with the reason
`invalid-body`.

For one client, the refused joins with the same reason share one entry in a
window. The entry names the token of the first of them, and the count of the next
entry can include joins with other tokens.

A runner whose proof verified can also get these entries, with the runner ID as
the subject:

| Action | Reason | What the server refused |
| --- | --- | --- |
| `runner.rotate.refused` | `new-key` | the new key is not valid |
| `runner.rotate.refused` | `new-key-proof` | the signature of the new key |
| `runner.handoff.refused` | `rate-limited` | a handoff request above the limit of its claim |
| `runner.claim.renew.refused` | `wrong-runner` | another runner holds the claim |
| `runner.claim.release.refused` | `wrong-runner` | another runner holds the claim |

The reason `wrong-runner` is not always an attack. A runner that lost its network
can send its renewal after its lease passed. If another runner took the operation
before that, the server writes this entry.

These entries never hold a runner ID that no proof verified, a join token, a
proof or the text of an error. The server limits the entries as for the session
exchange below. For one client, `runner-unknown` and `proof-key` share one entry
in a window, so that the time of the answer does not tell whether a runner ID
exists. The answer to the runner does not depend on the entry. A client that
closes its request during a read of the store writes no entry.

| Method and path | Body | Answer |
| --- | --- | --- |
| `POST /join` | join request | the runner ID, the pool, the lease |
| `POST /rotate` | the new key and its signature | 204 |
| `POST /heartbeat` | the claims of the runner | claims to cancel, lost claims, `rotateKey`, `draining` |
| `POST /poll` | the longest wait, at most 50 seconds | 200 with one phase or sweep, or 204 |
| `POST /claims/{operation}/handoff` | none | the handoff token |
| `POST /claims/{operation}/proxy-handoff` | none | the handoff token of the job proxy |
| `POST /claims/{operation}/renew` | none | the new expiry, the `lease` that starts, `canceled`, `sessionOpen`. With `sessionOpen`, the server renews nothing and there is no `lease` |
| `POST /claims/{operation}/release` | the reason, `exitCode` for the reason `launcher-exit`, and `refusal` for the reason `operation-pod-refused` | 204, 400 `invalid`, or 409 when the claim has a job session |

Every path but the join needs the header `Dustpan-Proof`:
`v1 sub=<runner ID> t=<Unix milliseconds> n=<nonce in hex> sig=<signature in base64url>`.
The signature is an Ed25519 signature of the runner key. It covers the
subject, the method, the path with its query, the SHA-256 of the body, the time
and the nonce. The server refuses a time more than 60 seconds from its clock.
On `/rotate`, `/poll` and `/claims/{operation}/handoff`, it keeps the nonce until
two minutes after the time of the proof, not after the time of the request. It
refuses a second proof with the same nonce. The exchange of a handoff token for a
job session (`POST /session`) is the fourth path that needs a nonce.

On these four paths, the server also compares the time of the proof with the
clock of the database. It refuses a proof more than two minutes old on that
clock with `bad-proof`. So a proof works one time only, also when the clocks of
the server instances differ. This has three limits:

- A failover to an asynchronous replica of the database can lose a nonce that the
  server kept just before. The proof can then pass again until it is too old.
- When the clock of the database goes back, an old proof can pass again, if the
  clock of the server instance also accepts its time.
- The protection starts when all server instances run this version. An instance
  of an older version uses its own clock.

If you get the message `proof of possession is too old on the clock of the
database`, synchronize the clocks of the server instances.

A refusal of a repeated nonce or of an old proof writes one denied audit entry in
the installation scope. Its action is `runner.request.refused` and its reason is
`nonce-replay` or `proof-stale`. The denial limiter bounds repeated entries.

A claim has one handoff token of each kind at a time. A second request for the
token makes the first one void, and writes the audit entry `handoff-replaced`.
The entry has the action `runner:claim`, the outcome `success` and the runner as
subject. Its changes are `event`, `operation`, `sessionKind`, `replacedState` and
`replacedExpiresAt`. Read `replacedState` as follows:

- `expired`: the normal case. A pod waited for a node longer than the 10 minutes
  of the token, and the runner asked for a new one.
- `good`: two requests used one claim. Check that the runner made both. If it did
  not, retire the runner.
- `used`: an exchange used the earlier token, and its session is gone.

The exchange of a void token answers `not-found`, because the server keeps no
record of it. Look for `handoff-replaced` with the operation of the claim to find
the cause. If the server cannot write the entry, the answer is an error and holds
no token. Nothing changes, and the first token stays valid.

Each server instance accepts two handoff requests in one second for one claim and
one kind of session. The next one gets 429 with the code `rate-limited` and the
header `Retry-After: 1`. It makes no token, and the current token stays valid.

The server keeps the nonce of the exchange after it checked the proof and
that the handoff token can open a session, and before the session opens. A
token that is unknown, used, expired, of the other kind, or on a lost claim
keeps no nonce: the server refuses the exchange with the answer of that
token, and the table of nonces does not grow with the requests of a caller who
has no real token. When the session does not open after that, the nonce
stays used, and the launcher signs a new proof with a new nonce for its next try.
Each exchange that the server refuses before it opens the session writes one
denial entry with the action `runner.session.refused` in the installation scope.
The same holds for the proxy session (`POST /proxy/session`). The entry holds
the unverified subject, the client address and one reason code, and never the
token, its hash, the key, the proof or the text of an error. The reason code is
one of `release` (no release header, a release that does not parse, or a release
outside the skew), `body` (the body cannot be read, or has more than 4 MiB),
`body-decode` (the body breaks a request rule, including a repeated
`stepUser` key), `token-form` (the token has no
handoff prefix, or is too long), `key` (the key is not an Ed25519 key),
`launcher-release` (the release in the body does not parse, or is outside the
skew), `challenge` (the signature of the session challenge does not match the
key), `proof-header` (the proof header is missing or does not parse), `proof-key`
(the proof has another subject or another key, or is too old), `nonce-replay`
(the server saw the nonce before), `proof-stale` (the proof is too old on the
clock of the database), `session-store` (the store cannot keep the
nonce) and one reason of a step user. The reasons of a step user are
`step-user-null`, `step-user-empty`, `step-user-type`, `step-user-key-unknown`,
`step-user-key-duplicate` (a backup check: the body rules refuse a repeated
key first, with `body-decode`), `step-user-key-missing`, `step-user-nested`,
`step-user-sign`, `step-user-fraction`, `step-user-exponent`,
`step-user-leading-zero`, `step-user-not-number`, `step-user-range` (above
4294967294), `step-user-invalid` (user 0 or group 0) and `step-user-proxy` (a
step user in the proxy exchange). A refusal of the token or of the claim, after
these checks, writes the
entry `handoff-refused`. The server limits the entries for each client address
(an IPv4 address in full, an IPv6 address by its first 64 bits), each reason code
and each window, so a flood of one reason from one address does
not hide a refusal of another reason. For a runner that the server authenticated, the
limit is for the runner and not for the address. When too many addresses
send refusals, the clients of one network (an IPv4 /24, an IPv6 /48) share one
entry. The entry `handoff-refused` then has the change `network`. It writes one count entry for the refusals
that it holds back. The refusal stands when the limit or a failed write stops an
entry.

The table of the limit holds at most 4096 keys. The keys of clients that no
credential verified use at most 1024 of them (one quarter), so a flood of
clients cannot take the keys of authenticated principals. Of these 1024 keys,
512 are for single clients and 512 are for networks. When the 512 keys of single
clients are in use, a refusal of a new client goes into one key for its network
(an IPv4 /24 or an IPv6 /48), with the same reason code. That key writes one entry
for each window. The entry names the network. The count entry that follows
gives the number of refusals and the first client of the network. When the 512
keys of networks are in use too, the refusal goes into the one entry for
refusals that the server cannot track one by one (action `denials:suppressed`).
One network can open more than one key of a network, because each action,
reason code and scope has its own key. All keys of networks together stay
inside the 512 of their room.

The join has no proof of an existing key. The join token and the signature of
the new key over the join challenge authenticate it. A join with the name of a
runner that is online fails with 409. A key older than 30 days gets
`key-expired`, and the runner must join again with a new join token.

A runner replaces its key before that. After 25 days the heartbeat answer has
`rotateKey`, and the runner sends a new key to `/rotate`. The runner loop in
`pkg/runner/client` does this when the program gives it a key store:

1. It stores the new key beside the old one, and only then sends it. If the
   store fails, it sends nothing and tries again after a later heartbeat.
2. It repeats the rotation with the same new key when it gets no answer. The
   server takes the repeat from the old key for 5 minutes.
3. It gives up the old key only after a heartbeat with the new key succeeds.

After a restart in the middle of a rotation, the program gives both keys to the
loop. The loop continues with the key that the server holds. Without a key
store, the loop writes a warning, and the runner must join again after 30 days.

A runner runs up to `concurrency` phases at a time, with one open poll. The
runner loop polls only while it has room for one more phase. When one claim is
lost or canceled, or its work fails, the other claims go on. A drain, from the
server or from the program, stops the polls: the loop ends after the open
poll and the running claims end. To stop them too, the program ends the context of the loop.

The program can give the loop a check that runs before each poll, for example
that the host can start its sandbox. After an error, the loop does not poll. It
writes a log record, waits and runs the check again. The heartbeats and the
running claims go on. A drain ends the check. The heartbeat does not tell the
server why the runner does not poll: read the log of the runner.

The loop renews each claim after a third of its lease, until the launcher opens
its session and renews the claim itself. When no renewal succeeds for a full
lease, the loop stops the work of the claim, because another runner can get it
then. The work can run for a short time more while it stops. A renewal or a
heartbeat with no answer ends before the next one. For the first lease, the time
starts at the answer of the poll. If that answer comes late, the work can end
late by the same time.

An administrator can change the lease of a pool while a claim runs. The next
renewal uses the new lease and answers it, and the loop uses it from then on. A
renewal with a lease that is not from 30 to 600 seconds stops the work of its
claim. If the answer with a shorter lease gets lost, the loop goes on with the
old lease until the next answer, so the work can run after the claim ends on the
server. The launcher also takes the new lease from each renewal. Its rules for the
end of the lease are in the [launcher reference](launcher.md).

When a heartbeat gets a refusal that the protocol does not have, for example an
error page of a proxy, or an answer that is too large, the loop takes no more work. The running claims end first, and then the
loop ends with the error. After `retired`, `bad-proof` or `key-expired`, the
running claims stop at once. An answer of 200 that the loop cannot read writes a
log record, and the loop goes on.

The loop learns from a renewal that the launcher opened its session. If the
runner loses its connection just after that, and the launcher keeps its own, the
loop stops the work after one lease, although the claim is still valid.

A poll takes the work from the pool of the runner. A runner never names the
kinds. The poll has the highest assignment version that the launcher of the
runner reads, and the server never claims a phase or sweep above that version.

A poll checks for work at once. When a job phase or a cloud sweep for the
pool starts on the same server instance, the poll checks again after the
transaction commits. It also checks every 5 seconds for work from other
instances or a missed signal. With no work, the poll returns 204 at the end
of the requested wait (at most 50 seconds), or at once when the server shuts
down. A draining runner waits without
a claim. If an administrator retires the runner, the wait ends at the
next check.

Each server instance counts requests separately. In each second on its
clock, it accepts up to 10 polls per runner ID and 50 requests per job
session ID across the paths that use the session key. It deletes each
counter after 5 minutes without a request. Each runner can have only one
open poll per instance.

Above either request rate, the server returns 429 `rate-limited` with
`Retry-After: 1`. It records the refusal in the installation audit log as
`runner.poll.refused` or `runner.session.refused` with reason `rate-limited`.
The denial limiter bounds repeated entries. Wait 1 second and retry with
a new proof.

A second concurrent poll below the rate limit gets 429 `rate-limited` with
`Retry-After: 5`. In both cases the first poll stays open.

When the lease of a claim lapses,
the next poll of any runner of the pool can take the work with a new claim
token. The runner that held the lapsed claim gets `claim-lost` on its next
renewal, and the claim is in `lost` in its next heartbeat. The runner renews a
claim after a third of the lease.

Before a poll gives a phase of a job to a runner, the server checks the gates
of the unit of the job again, as at the start of the job. An enforced gate at
`change.propose` or `state.write`, also one saved after the start, refuses the
claim. An enforced gate at `change.planned` or `change.apply` refuses the claim of a job
that changes resources or state. A gate in evaluate mode refuses nothing. When the server cannot read
the gates, the runner gets no phase, and the job waits with the reason
`gates-unread`. The server reads the gates again after the wait. A refused claim fails the phase and the
job, with a reason that names each gate. The job does not wait for the gate
to go: a person deletes the gate and starts a new run.

The server also refuses the claim of a job that changes resources or state while a part
of the server is missing: the code of the job for the runner, or the check of the claim
on the resources. The reason names each missing part. No change of a gate helps.

The runner gets no phase from a refused claim,
and the poll looks for other work of the pool. The refusal writes an audit
entry with the action `runner:claim`, the outcome `denied`, the runner, the
unit, the job ID and the reason.

A poll never repeats a change. When the lease of a claim lapsed after a step
that can change resources began, the next claim of that phase is refused. The
phase and the job fail with a reason that names the step. The refusal writes
the same audit entry: the action `runner:claim`, the outcome `denied`, the
runner of the poll, the unit, the job ID and the reason. Read the state of the
unit before you start a new job. The same applies to a job that a person canceled
after the change began. When the namespace of the unit no longer exists, the server
writes a log line and no audit entry.

The launcher of a claim must open its job session within 30 minutes of the
claim. After that time, a renewal of a claim with no job session gives the
claim back through the job service, with the same rules as a release, and
answers `claim-lost`.

A release gives the claim back through the job service, with the same rules as
the end of a claim. When no step that changes resources began, the phase waits
for the next claim. Else the phase fails. A release of a claim that has a job
session fails with 409, because the launcher holds the claim.

The server checks the `reason` of a release with an allowlist:

| Reason | `exitCode` | What the server does |
| --- | --- | --- |
| `step-user-refused` | none | Releases the claim, then writes the audit entry `claim-refused`. |
| `launcher-exit` | 64, 65, 66 or 67 | Releases the claim, then writes the audit entry `claim-refused` with the change `exitCode`. |
| `operation-pod-refused` | none | Releases the claim, then writes the audit entry `claim-refused` with the change `refusal`. |
| `image-pull-failed` | none | The coordinator could not get the image. The server does the same as for `step-user-refused`. |
| `sandbox-start-failed` | none | The sandbox did not start, so no launcher ran. The server does the same as for `step-user-refused`. |
| `work-refused` | none | The coordinator does not accept the work. The server does the same as for `step-user-refused`. |
| Any other text, or none | ignored | Releases the claim, then writes the audit entry `claim-released` with the reason. |

The reason `operation-pod-refused` is for the pod of an operation. No user can
start a job in that pod yet, so no coordinator sends this reason. The field
`refusal` holds one of the refusal codes of
[the pod of an operation](../guides/runners.md#refusals-of-the-pod). A release
with this reason and no `refusal`, an unknown code or an `exitCode` gets 400
`invalid`. A `refusal` with another reason gets 400 `invalid`. The claim stays.

A release with `launcher-exit` and no `exitCode` or another value gets 400
`invalid`. An `exitCode` with another refusal reason gets 400 `invalid`. The
claim stays. A claim of a sweep pool takes no refusal reason and gets 400
`invalid`.

Another reason is at most 256 bytes of UTF-8 text with only printable
characters: no CR, LF, tab, other control character or format character. A
reason that is longer or that has such a character gets 400 `invalid`, the
claim stays, and the server writes a denied audit entry with the action
`runner.claim.release.refused` that holds no byte of the reason.

The audit entry `claim-released` has the action `runner:claim`, the outcome
`success` and the runner as subject. Its changes are `event`, `operation` and
`reason`, and its reason is the reason of the release. Read it through the audit
API, for example `GET /api/audit/entries?organization=<namespace>`. If the append
fails, the answer is an error and the release stays.

The audit entry `claim-refused` has the action `runner:claim`, the outcome
`denied` and the runner as subject. Its changes are `event`, `reason`,
`exitCode` (only with `launcher-exit`), `refusal` (only with
`operation-pod-refused`) and `release`. The change `release` is
`released`, `failed` or `phase-failed`. If the append fails, the answer is an
error and the release stays.

Each release with a refusal reason, all rows of the table except the last, adds 1
to the count of refusals of the phase. The third one fails the phase, and the
change `release` is `phase-failed`. The reason of the job names the last refusal,
for example `the runner refused this phase 3 times. The last reason is
image-pull-failed.` The job names the runner, the reason and the time of each
refusal in the field `refusals` of the phase. When the plan is stale and the plan
phase runs again, the count starts at zero and the list is empty.

After the first and the second refusal, the phase goes to another runner first.
For 2 minutes, the runners that refused the phase do not get it. This applies
only when another runner of the pool is online, is not draining and has the
labels that the job requires. When there is no such runner, each runner can get
the phase at once. The server does not look at the work of the other runners, so
the phase can wait for a busy runner until the end of the 2 minutes. A give-back
of another runner does not end that time.

Another reason does not count. Use it when the runner itself
stops, for example `runner-stopping`.

## The job session

The launcher of a claim exchanges its handoff token for a job session, and then
calls these paths. They need a job session and never accept a runner key. A
runner key cannot call them.

| Method and path | Body | Answer |
| --- | --- | --- |
| `POST /session` | the handoff token, the new public key, the signature of the session challenge, the release | the session, its lease, and the assignment |
| `POST /session/renew` | none | the new expiry, the `lease` that starts, `canceled` |
| `POST /session/steps/{step}/begin` | none | 204 |
| `POST /session/steps/{step}/end` | the exit code, the times, the number of chunks and the SHA-256 of the log | 204 |
| `PUT /session/steps/{step}/logs/{seq}` | one chunk of the log, at most 64 KiB (65,536 bytes), within the caps of the step and the phase | 204 |
| `PUT /session/plan/uploads/{part}` | one part of the plan, `plan-display` or `plan-apply` | 204 |
| `POST /session/plan/commit` | the kind, the size and the SHA-256 of each part, 1 to 8 parts | 204 |
| `GET /session/source` | none | the code of the job, as a git pack, with its commit, size and hash in the headers |
| `GET /session/plan/parts/{part}` | none | the part, with its size and hash in the headers |
| `POST /session/credentials` | the name of the step | the job token of the step and its expiry, and the values of the profiles of the job. For a pool with the git credential mode `forge`, also the git credential of the step |
| `PUT /session/unstored-state/{step}` | one recovery file, with `Dustpan-Content-SHA256` in the header | 204 |
| `POST /session/finish` | `succeeded` and a reason. After a destroy, also `resourcesLeft`. When the launcher ended its steps because its lease ended, also `leaseLost`. For a changing step with a recovery file, `unstoredState` with `step`, `result` (`kept` or `lost`), `size`, `sha256` and the loss `reason` | 204 |

This version of the server does not use `leaseLost`. While the claim is live, it takes the result
as a normal one, and the apply claims of the job end. A state lock that the step still holds stays.
After the lease, it answers `claim-lost`.

The server does not take the word of a runner for a success. `succeeded: true`
needs an end record under the current claim for each step of the phase, with the
exit code 0 or for a step that may fail. A phase with no step does not succeed,
and an apply phase needs a step that can change resources and that did not end
with the exit code -1. A step that did not start has the exit code -1, and a step
that a signal ended has 128 plus the signal number. A plan phase whose steps
declare an output `plan-display` or `plan-apply` needs a stored plan with each of
these parts. Otherwise the answer is 400
`invalid`, and the audit log gets a `runner.finish.refused` entry with outcome
`denied`. It keeps the first refusal of a runner in each window and counts the
others in the next entry. The refusal does not end the phase and does not release
the claim. If the claim then ends and a step that changes resources began, the job
fails, and its reason tells the user to read the state of the unit first.

A launcher sends the recovery file of a changing step to
`PUT /session/unstored-state/{step}`. The session proof signs the
`Dustpan-Content-SHA256` header. The server checks the body against that hash
and the limit of 32 MiB, then binds the encrypted bytes to the exact job,
attempt, invocation, step and claim. A live launcher session of the claim sends
it before the finish. After the claim lease ends, the original session can send
it through the late window of 15 minutes, before the finish, a takeover or a
restore fence. The window stays after a person releases the hold, but a late
file serves only as evidence. An identical retry returns 204 with the original
receipt. Other bytes answer 409 `conflict`. A closed window, another session or
a step that did not start answers 409 `claim-lost`. A file above the limit
answers 413 `too-large`. The finish with `result: kept` must name a file that
the server has for the attempt and step. Otherwise the finish answers 400
`invalid`. A `lost` report records the loss of the step and never replaces a
kept file.

A step of the assignment with `countResources: true` is the last step of a destroy that
changes resources. When it ends with the exit code 0, the launcher counts the managed
resources in the state and sends `resourcesLeft` with the finish. `count` is the number.
`state` names the state that the launcher counted: the SHA-256 of its serial, a slash and
its lineage, in lower case hexadecimal. The server uses the count only for a state that
the client encrypted, and only when `state` names the current state. A launcher that
cannot count leaves `resourcesLeft` out. No `count`, a `count` below 0 or another form of `state`
gets 400 `invalid`. The [jobs reference](jobs-api.md#the-end-of-a-destroy) has the end of the
job for each case.

The exchange has no proof of an existing key. The handoff token and the
signature of the new key authenticate it. Its `Dustpan-Proof` subject is the
SHA-256 of the handoff token in hex, and the new key signs the proof. A second
exchange with one token gets `token-used`. The exchange of a claim that is not
live, or that the launcher asks for more than 30 minutes after the claim, gets
`claim-lost`. The assignment holds the steps of the phase, the unit, the tool
and the git credential mode of the pool. It has `timeLimit`, in milliseconds,
when the phase has a time limit: the launcher stops the running step at the
limit and starts no other step. It holds no secret. The assignment of a
job that names a commit has `source`: the `commit`, the `objectFormat`, the
`directory` of the code, and the `packSha256` and the `packSize` of the code. The
last two are empty until the server has the code. The assignment of an apply phase right after a plan phase has `plan`: the
ID of the plan that this plan phase stored, and the `kind`, `size` and `sha256`
of each part. It also has `applyPath`, the path in the checkout where the steps of
the apply phase read `plan-apply`. This is the path that the plan phase declared
for its output `plan-apply`. The plan has no `applyPath` when the plan phase
declared no such output, more than one, or a path outside the checkout. The
launcher then starts no step.
The plan comes from the job of the claim, never from the request.
The assignment of a plan phase, and of an apply phase with no plan phase right
before it, has no `plan`.

The server checks the plan before it sends it, and before each read of a part:

- The job is the job of the claim, its unit is in the namespace of the pool of
  the runner, and the phase belongs to the operation of the session. Else the
  answer is 409 `claim-lost`.
- The plan exists and is not redacted. Its ID is `pln-` and 1 to 64 characters
  `a-z`, `0-9` and `-`. It has the part `plan-apply`, no part kind twice, each
  size from 0 to 268435456 bytes, and each `sha256` in lowercase hex. Else the
  answer is 409 `plan-stale`.

A refusal writes one `runner.session.refused` entry with outcome `denied`. Its
reason is `plan refused: reason <code>; phase <index>`, and the code is
`job-mismatch`, `namespace-mismatch`, `operation-mismatch`, `no-plan`,
`plan-redacted` or `plan-invalid`. The entry holds no text of the stored plan.

An assignment with profiles needs version 3. A file set or run variables
require version 4, even when the job also uses profiles. The server
refuses an invalid phase index or assignment version with 400 `invalid`.
Before the server returns the file set digest and sizes or the `variables` flag,
it checks the job, namespace, pool, current phase, operation and runner
against the claim. The job must be running or canceling. The server checks
the session again after it reads the job. A mismatch in this claim check or a lost claim gives
409 `claim-lost` and a `runner.session.refused` denial for the runner.
The assignment contains no file contents or variable values. The supplied
launcher accepts versions up to 3.

A session request may carry `stepUser`: an object with exactly the keys `uid`
and `gid`, each a decimal integer from 1 to 4294967294 with no sign, fraction,
exponent or leading zero. The launcher gives it only when its steps run as a
user other than the launcher user. A request without `stepUser` runs its steps
as the launcher user. A request with a valid `stepUser` opens the session and
writes one audit entry `runner.phase.step-user` with outcome `allowed`, the UID
and the GID. Any other value gets 400 with the code `invalid`, opens no session
and writes one `runner.session.refused` entry with outcome `denied` and the
fixed reason of its class. A launcher with a step user needs a memory volume
directory (`--secrets-dir`) with mode 0711 that the step user can search. The
path of that directory has at most 55 bytes, for the path of the helper socket.

Every other path of the session has a `Dustpan-Proof` whose subject is the
session ID, signed with the key of the session. A session that does not exist,
and a proof that does not match its key, get the same `bad-proof` answer. A
session whose claim is no longer live gets `claim-lost`. This holds for a lease
that passed, for a claim that another runner took, and for a claim that the
launcher ended. A runner that an administrator retired gets `retired`.

A renewal moves the expiry of the claim to the lease of the pool from now. It
also works during a cancel, and then it answers `canceled: true`. The launcher
stops its step with the grace period of the step, and still sends its last log
chunks and its finish. During a cancel, each of these requests gets 409 with the
code `canceled`: a new step, the credentials of a step, a proxy handoff token, a
proxy session and the credential of the upstream proxy. The launcher session can
still open, so that the launcher reports the end of the phase.

A renewal works during a cancel for 12 minutes after the server records the cancel:
the longest grace period of a step (10 minutes) and the time for the last log chunks
and the finish (2 minutes). After that, a renewal gets `claim-lost` and does not
move the expiry. The claim then expires, and the job ends as canceled. A launcher
that ignores a cancel cannot keep its claim longer than this.

After a cancel of the job, the server refuses a new step with 409 `canceled`. It
writes one denied entry with the action `runner.step.refused`, which names the
claim, the job and the step. The step that runs can still end.

A log chunk has a number from 0. If the launcher sends a chunk again with the same
number and the same body, the server stores it once. A known number with another body
gets `conflict` with the message "chunk <n> of step <step> has another hash". A
new chunk that is not the next number gets `invalid` with the message "chunk <n>
of step <step> is not the next one, which is <m>". The header `Dustpan-Content-SHA256` has the SHA-256 of the body
in hex, and the proof signs that value. The server compares it with the hash of
the bytes that it received before it stores any of them, and answers
`bad-proof` for another body. A step has at most 20,000 chunks and 256 MiB.
All the steps of a phase have at most 100,000 chunks and 1 GiB. A new chunk
that passes one of these caps gets `invalid` with the message "the log of the
step or of the phase is at its cap". The server stores none of the bytes of a
refused chunk.

For each refused chunk, the server writes an audit entry with the action
`runner.log.refused` in the namespace of the pool. The entry names the reason,
the claim, the job and the step, and never holds the bytes of the chunk. The
entry of a step name that is not valid does not hold the name. For one runner,
the audit log keeps the first refusal of each window and counts the others in
the next entry.

| Reason | Cause | Answer |
| --- | --- | --- |
| `cap-chunk-number` | the number of the chunk is at the cap of 20,000 chunks of a step | `invalid` |
| `cap-step` | the chunk passes the cap of 256 MiB of a step | `invalid` |
| `cap-phase` | the chunk passes the cap of 100,000 chunks or 1 GiB of a phase | `invalid` |
| `body-unreadable` | the server cannot read the body of the chunk | `invalid` |
| `chunk-too-large` | the chunk has more than 64 KiB (65,536 bytes) | `invalid` |
| `hash-header` | the signed `Dustpan-Content-SHA256` is not a SHA-256 | `invalid` |
| `hash-body` | the body has another SHA-256 than the signed `Dustpan-Content-SHA256` | `bad-proof` |
| `hash-mismatch` | a stored chunk with the same number has another hash | `conflict` |
| `out-of-order` | the chunk is not the next one | `invalid` |
| `step-invalid` | the step name is not valid | `invalid` |
| `name-or-number-invalid` | the chunk number is not a number from 0, or the recorder refuses the step name or the number | `invalid` |
| `unknown` | the recorder refuses the chunk with a cap or a rule that the server does not know | the answer of the error of the recorder |

The end of a step names the number of chunks and the SHA-256 of the whole log.
It must have `exitCode`: the server refuses an end with no `exitCode`, or with
`null`, with 400 and the code `invalid`.
It also names `cleanupMode` and, after a failed sweep, `sweepFailure`. The
`cleanupMode` is `pid1`, `subreaper` or `process-group`. The server refuses an
empty or unknown mode with 400 and the code `invalid`. The `sweepFailure` is
empty, or one of `subreaper`, `survivor`, `cap-rounds`, `cap-time`, `proc` and
`helper`. The server refuses another value in the same way. The server compares
both the chunks and the hash with the log that it stored, and answers `conflict`
when they differ. A step end with another cleanup mode than the first one gets
`conflict`, as an end with another exit code does.

A step end of a session with a step user carries `runAs`: the user and the
group that the step ran as. The value is an object with exactly the keys `uid`
and `gid`, each a decimal integer from 0 to 4294967294 with no sign, fraction,
exponent or leading zero. A session with a step user must send `runAs`, and it
must name the step user of the session. A session without a step user must send
no `runAs`. A step end that breaks these rules gets 400 with the code `invalid`.
The server stores no step end and writes one `runner.step.end-refused` entry
with outcome `denied`. The job API shows `runAs` on each step, or `null` when
the step record has none.

A step end can carry `helperDenials`: a list of the connections that the
helper socket refused during the step. Each entry has a `reason` and a
`count`. The `reason` is `peer` (the peer is not the step user), `peercred`
(the launcher could not read the peer credentials), `request` (the request or
the answer write failed a check), `limit` (more than 16 open connections) or
`deadline` (no full line in 5 seconds). The server also accepts `key`, `step`
and the reasons that start with `shared-`. They are for
[the pod of an operation](../guides/runners.md#refusals-of-the-helper), and no
launcher sends them yet. The list has at most one entry for each reason, 14 in
all, and each `count` is from 1 to 2147483647. The server answers
400 with the code `invalid` for an unknown reason, a reason twice, a list that
is too long or a count outside the range, and writes one
`runner.step.end-refused` entry. For each step end with at least one entry,
the server writes one audit entry with the action `runner.helper.denied` and
the outcome `denied`, before it answers 204. The entry names each reason and
its count. When the server cannot write the entry, it answers 503 with the
code `unavailable`, and the launcher sends the end again.

A step end can also carry `gitRefusals`: a list of the git requests that the
launcher refused because of their repository. Each entry has these fields:

| Field | Content |
| --- | --- |
| `reason` | `git-other-repository`: the path names another repository. `git-no-path`: git sent no path. `git-path-invalid`: the path is not a repository path, or it holds a token or the whole value of a run variable. `git-more-refusals`: the refusals that have no entry of their own. |
| `repository` | The repository of the request, at most 1024 bytes. Only the reason `git-other-repository` has this field. |
| `count` | The number of requests with this reason and this repository, from 1 to 2147483647. |

The list has at most 16 entries, and no two entries have the same reason and
repository. The server answers 400 with the code `invalid` for a list that
breaks a rule, and writes one `runner.step.end-refused` entry.

For each entry of the list, the server writes one audit entry before it answers
204. The audit entry has the action `source:fetch`, the event
`git-request-refused` and the outcome `denied`. It names the step, the reason,
the repository, the count and the connection. The job, the namespace and the
stack or workspace come from the claim of the session. When the server cannot
write an entry, it answers 503 with the code `unavailable`, and the launcher
sends the end again.

For each step end with a `sweepFailure`, the server writes an audit entry with
the action `runner.step.sweep-failed` and the outcome `failure`, in the
namespace of the pool, before it answers 204. The reason is
`sweep failed: reason <reason>; claim <operation> token <n>; job <job>; step <step>`.
When the server cannot write the entry, it answers 503 with the code
`unavailable`. The launcher sends the end again, and the server writes the entry
on the retry. The step end holds no process name.

The server writes the entries for `helperDenials`, `gitRefusals` and
`sweepFailure` one time in each minute for each step, also when the launcher
sends the step end again. The next entry has the number of step ends that wrote
no entry. For `helperDenials` and `sweepFailure`, the reason then ends with
`; <n> further reports since the last entry`. For `gitRefusals`, the entry has the
change `suppressed`. When the launcher sends no more step ends, the number goes
to one entry in the installation log, as
[each other limited refusal does](../guides/audit-log.md). That entry has the
outcome `denied`, also for a failed sweep. Its subject is the session, its
object names the step, and it has the ID of the job. For the reports above the
limit of keys below, the action and the object are `*`. The number is the number of
step ends, not of the git requests or the connections that they report.

A later step end in the same minute can have other reasons. Its reasons get no
entry, only the number does. A session has a limit of 64 keys, one for each
report of each step. The reports above the limit share one key, so they get one
report in each minute. When the server has no room for a new key, the report can
get no entry of its own: the entry with the action `denials:suppressed` then has
the number of such reports and refusals. Clients that the server did not
authenticate cannot cause this alone, because the keys of their addresses have
one quarter of the room at most.

Read the entries of a failed sweep with:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- \
  "$SERVER/api/audit/entries?organization=acme&pageSize=50"
```

The server answers `conflict` when the chunks or the hash differ. A step end that repeats the first one changes nothing. A
step end with another exit code than the first one gets `conflict`, and the
stored exit code stays. For each step end that the server refuses after it
checks the proof of the session, it writes an audit entry with the action
`runner.step.end-refused` in the namespace of the pool. The entry names the
reason (`conflict`, `claim-lost`, `canceled`, `invalid`, or `unavailable` when
the server cannot record the report), the claim, the job and the step, and
never holds the exit code. A session whose claim is no
longer live gets `claim-lost` before the server checks the proof. Each step end
that the server refuses before the proof check, or at it, also writes an entry
with the action `runner.step.end-refused` in the installation scope. The reason
is one of `release` (no release header, or a release outside the skew),
`body-too-large` (the body has more than 4 MiB), `body-unreadable` (the server
cannot read the body), `bad-proof-header`, `subject-bound`, `unknown-session`,
`claim-lost`, `retired`, `unavailable` (the lookup of the session fails) and
`bad-proof` (the signature, the time or the nonce is not valid). No proof
authenticated the request, so the entry is marked as not verified. It holds the
session ID only as a hash of 16 hex digits, and only when the header gives a
session ID that is inside the bounds (`unknown-session`, `claim-lost`,
`retired`, `unavailable` and `bad-proof`). It holds no runner, claim, job or
token text. The server limits these
entries for each client address in one window, and writes one count entry for
the rest. The refusal stands when the limit or a failed write stops an entry. A
finish ends the phase once. A second finish gets `claim-lost`, because the
phase has no live claim.

A plan phase stores its plan in two kinds of call, as a multipart upload does.
Each `PUT /session/plan/uploads/{part}` seals one part with the key of the plan
and stores it. The header `Dustpan-Content-SHA256` has the SHA-256 of the part in
hex, the proof signs that value, and the server deletes the part and answers
`bad-proof` when the bytes that it received have another hash. A part has at
most 256 MiB. The server holds the part in memory only while it streams it. It
keeps no plaintext on disk, so any instance of the server can serve any call of
the session. A part that the launcher sends again with the same content changes
nothing.

A part is not readable until the commit. `POST /session/plan/commit` names the
parts of the plan (one or two). The server reads each stored part back and
compares its size and its SHA-256 with the named ones. When one differs, the
server answers `conflict` and stores no plan. The staged parts stay, and the
launcher can send the right commit. When all match, the server stores the plan
with the state version of the phase, in one transaction. A plan that read an
old state version fails the phase, and the answer is `plan-stale`. A second
commit with the same parts changes nothing and answers 204, so a launcher can
send its commit again when it lost the answer. A commit with other parts, and
an upload after the commit, get `conflict` and change nothing.

A part that no plan names is not kept. The artifact sweep deletes the parts of
a plan that never committed when the claim that uploaded them is no longer live,
and it deletes each part that the committed plan does not name. It deletes only
blobs that are older than one hour, and it keeps the parts of a claim that is
live.

`GET /session/source` streams the code of the commit that the job names, as one
git pack. The commit comes from the job of the session, never from the request,
so a launcher cannot read the code of another job. The headers `Content-Length`,
`Dustpan-Commit` and `Dustpan-Pack-SHA256` have the size, the commit and the hash
that the server stored, so the launcher checks the bytes that it received. The
stream ends after 10 minutes, and a session has at most two streams at the same
time: one more gets `rate-limited`. While the server still gets the code from the Git
host, the answer is `source-not-ready` with `Retry-After`. When the code never
comes, the answer is `source-failed`, and `message` has the reason. A job that
waited during a restore gets it too, because a backup has no code: start the job
again. A job that names no commit, and a sweep, get `not-found`.

The launcher does not get this code from the Git host. The server gets it, with
these rules:

- The server checks the resolved address of each connection. It refuses an
  address that is not public, unless `--git-host-allowed-ranges` allows its
  range. See [Connect GitHub](../guides/connect-github.md).
- The server sends the credential of the connection only to the Git host of that
  connection. It does not follow a redirect.

After a redirect, the answer is `source-failed`. After a refused
resolved address, the server tries again, because the name can get another
address. After the last try, the answer is `source-failed`. For each refusal,
the server writes an audit entry with the action `source:fetch`, the outcome
`denied` and the reason `redirect` or `address-refused`.

`GET /session/plan/parts/{part}` is for an apply phase. It streams one part of
the plan that the job stored in its plan phase. The plan comes from the job of
the session, never from the request, so a launcher cannot read the plan of
another job. The headers `Content-Length` and `Dustpan-Content-SHA256` have the
size and the hash that the server stored, so the launcher checks the bytes
that it received. A plan that a redaction deleted, and a part that the plan does
not have, get `not-found`.

`POST /session/credentials` gives the job token of one step. The token is for
the state of the unit of the job only. The launcher gives it to the tool
through the credentials helper or the credentials file of the tool. The claim
answer and the assignment hold no job token. The session needs a live claim,
and the claim must be of a job phase and not of a sweep. The server makes the
token for the starter of the job, so the starter must still exist, must not be
disabled, and must still hold the action that starts the job on its unit. For a
job with a profile, the answer also has `files`, `variables`, `values` (the values
for OpenTofu), `secrets` (each text that a log must hide) and `profiles` (the
revisions that the server opened). The server opens the
profiles before it makes the token, for a step of the role `tool` only, and checks
the attachments, their authority, the code location, the branch and the gates
again. A refusal gets `profile-refused`, and the step gets no token. The
answer is `Grant lost` with the code `grant-lost` and status 403 when the
starter does not. The name of the step must be a step of the phase. A name with
a character that a step name does not allow gets `invalid`.

The token ends at the earlier of two times: the end of the claim, and the start
of the step plus its timeout plus a grace period. It also ends when the job
ends, and at the latest 12 minutes after a cancel. During a cancel, the token
only writes state under the lock that the job already holds and releases this
lock. A phase that did not pass the apply decision only releases the lock. The answer and the audit entry give the expiry at the time of issue.
The audit entry also gives the step deadline (`stepDeadline`): the start of
the step plus its timeout plus the grace period.
Renewing the same claim before the lease ends keeps the token valid up to the
new lease end or the step deadline, whichever comes first. A takeover ends
the old token, also before the step deadline. A new request for the same step
gives a new token with a new step deadline. The server shows the
secret in this answer only. It writes one audit entry for each token. The entry
names the job, the step and the expiry, and holds no secret. A refusal after
the proof check writes an audit entry too, also for a step name that is not
valid and for a canceled job (the reason `canceled`). The entry shows a fixed placeholder in place of that name. A failure of
the server, for example a store that does not answer, writes an audit entry
with the outcome `failure` and the reason `server-error`, and the answer is 5xx.
When that entry cannot be written, the server writes a log record and still
answers 5xx. A refusal before the proof check, a
claim that is not live (`claim-lost`) or a runner that was retired (`retired`),
writes one log record and no audit entry.

For a pool with the git credential mode `forge`, the answer can also hold the
object `git`, the git credential of the step:

| Field | Content |
| --- | --- |
| `git.host` | The host of the git address of the repository, with its port when the address has one. |
| `git.repository` | The path of the repository on `git.host`, for example `acme/infra`. It has no `/` at the start and no `.git` at the end. |
| `git.username` | The user name that the Git host expects with the token. |
| `git.token` | The token. The server shows it in this answer only. |
| `git.expiresAt` | The time after which the Git host refuses the token. |

The token reads only the repository of the code location of the job, on the
connection of that code location. It expires within one hour. The launcher
gives it to git only for `git.repository` on `git.host`, only over HTTPS and
only until `git.expiresAt`. A git request for another host, for another port of the host
or for a name under the host gets no credential. A job that ends or is canceled
does not end the token at the Git host: the token works until `git.expiresAt`. A
pool with the mode `none` or `custom` gets no `git` object.

When the Git host or the budget of the app asks the server to wait, the answer
is 503 with the error code `unavailable` and the time to wait in `Retry-After`,
in seconds.

The server writes one audit entry with the event `git-credential-issued` for
each git credential. The entry names the job, the step, the host, the
repository, the connection and the expiry, and holds no token. When the server
gives no git credential to a pool with the mode `forge`, the answer holds the
job token and no `git` object, the step runs, and git gets no credential. The
server then writes one audit entry with the event `git-credential-refused`, the
outcome `denied` and one of these reasons:

| Reason | Cause |
| --- | --- |
| `git-no-location` | The job has no code location, or the server has no Git host connections. |
| `git-not-a-connection-repository` | The repository of the code location is not a repository path of the connection, for example an address of another host. |
| `git-connection-refused` | The connection does not exist, or the server may not use it for the namespace. |
| `git-token-not-scoped` | The connection cannot give a token for one repository that expires within one hour. A connection that authenticates with its own token is such a connection. |
| `git-address-invalid` | The git address of the repository is not an `https` address with a host, no user and the path of the repository. |
| `git-token-refused` | The Git host refused the token, for example because the repository does not exist. Or the outbound address rules of the server refused the API address of the Git host. |

When the Git host does not answer, the server issues no job token, writes an
audit entry with the outcome `failure`, and answers 5xx. The launcher asks
again.

The launcher refuses a git request for another repository of `git.host`, and a
request with no path. Git then gets no credential, and the end of the step
reports the refusal in `gitRefusals`.

This release does not yet configure git in a step to use the credential helper
of the launcher. To configure it in the image of the step, see
[Read the repository of the job with git](../guides/runner-pools.md#read-the-repository-of-the-job-with-git).

A route of the tool, for example the state of another unit, answers 403 with the
text `job token is for one unit only. Read the job to see its unit.` A job token
that is not known, or that ended, gets 401 with the text `job token ended. Read
the job state.` A job token cannot call the REST API.

### Sweeps

A sweep is a durable operation of a pool of the purpose `sweeps`. A poll of a
runner of that pool claims it, and the claim gives the launcher the work of the
sweep with no steps.

The claim reads the purpose of the pool and the fence of its namespace in the
same database transaction. When the purpose is not `sweeps` or the fence
changed, the poll gets 204 with no work, and the sweep stays queued.

The report of a sweep goes up under the job session of the sweep claim. A
session of a sweep has no steps, no logs, no plan and no
credentials, so those paths are not used by a sweep.

`PUT /session/sweep-report` takes the report of the sweep, with the header
`Dustpan-Content-SHA256`. The proof of the launcher signs that hash. A body that
does not have the signed hash gets 401 `bad-proof`. A request of a session that
is not a sweep session gets 400 `invalid`, and a request of a session that lost
its claim gets 409 `claim-lost`. The server checks the proof and the session
claim before the handler runs. Each refusal of that check on a session route,
for example an upload, a step or a finish, writes a denial entry. Examples of
such a refusal are a proof of another key and a missing hash header. The denial
entry has the action `runner.session.refused` and the reason of the refusal.
Each refusal of the handler writes an audit entry with the action
`runner.sweep.report.refused`. A sweep has no finish. A finish of a sweep
session gets 400 `invalid` and writes an audit entry with the action
`runner.sweep.finish.refused`. The reason of that entry names the code
`runner.sweep-no-finish`. When a poll takes a sweep claim and then
refuses it because the pool or its fence changed, the server releases the claim
and writes an audit entry with the action `runner.sweep.claim.released`. When
a poll asks for a sweep claim that the server refuses before it takes a claim,
for example for a pool that does not run sweeps, a kind of another pool or a
fence of another namespace, the server writes an audit entry with the action
`runner.sweep.claim.refused`.

The server serves the route and gives sweep work to a sweep pool when it has a
sweep store, a blob store, a durable store and a secret key store. The built-in
SQLite and PostgreSQL stores have all four. A server that does not have all
four gives no sweep work, and a report to the route gets 404 `not-found` with
this message:
`the server has no scan store; start it with --database set to a SQLite or PostgreSQL database`. A
poll that claims a sweep moves it
to `running`. A release moves it back to `dispatched`. A report that the server
accepts moves the sweep to `matching` and ends the claim.

The report is lines of JSON. The first line is the header, and each scope of
the header must be a scope of the target of the sweep. Each other line is one
record, and the server skips an empty line after the header. The bounds are
1 GiB for the report, 64 KiB for one line and 5,000,000 records. A report above
a bound gets 413 `invalid`. A report with no header, a malformed line or a
scope outside the target gets 400 `invalid`. The server writes the report
encrypted under a key for each attempt, and deletes it when the report is
refused or the sweep does not end. A crash between the upload and the end of
the sweep can leave the encrypted report without a reference. No cleanup
deletes such a report yet. The upload ends the claim, so a second upload gets 409
`claim-lost`. A report whose pool is no longer a pool of the namespace with
the sweep purpose gets 409 `claim-lost`. The sweep ends failed.

The exchange of the handoff token of a sweep claim at `POST /session` answers
the session and the assignment of the sweep, with no steps. A sweep session
cannot call the step routes, the log route or the finish route. Each of these
calls gets 400 `invalid`.

## The job proxy session

The job proxy of a claim exchanges its own handoff token for a proxy session.
The token comes from `POST /claims/{operation}/proxy-handoff` and is a
different token from the handoff token of the launcher. A session of one kind
cannot call the paths of the other kind. A call with the wrong kind gets 403
with the code `wrong-session-kind`. See
[Set the proxy settings of a runner pool](../guides/job-proxy-pool-settings.md)
for the settings that the assignment carries.

| Method and path | Body | Answer |
| --- | --- | --- |
| `POST /proxy/session` | the proxy handoff token, the new public key, the signature of the session challenge, the release | the session, its lease, and the proxy assignment |
| `POST /proxy/session/upstream-credential` | none | the user name and the password of the upstream proxy |
| `POST /proxy/session/records/{seq}` | a batch of the records of the job proxy | none (204) |

The proxy assignment has the namespace, the unit, the operation, the rendered
rules with their digest, the server host, the allowed ranges and the upstream
URL. It never holds the credential. The proxy reads the credential with the
second path, and each read writes an audit entry. Each refusal of a canceled job
on these paths writes a denied entry with the reason `canceled`.

The open of a proxy session also opens the proxy log of the claim. If the server
cannot store that log, it opens no session.

A batch of records has a number from 0 and the body `{"records": [...]}` with 1
to 1,000 records and at most 1 MiB. A record has the fields `id`, `part`
(`start`, `end` or `refused`), `time`, `operation`, `mode`, `method`, `host`,
`path`, `rule`, `reason`, `status` and `bytes`. It has no query, no header and no
body of the request. The path is complete, so a secret in a path, for example in
the URL of a webhook, is in the record. All records of a batch have the operation
of the job. A request has one `start` and one `end`, or one `refused`. If the job proxy sends a batch again with the same number
and the same records, the server stores it once. The proxy log of one session has
at most 50,000 batches and 256 MiB.

After the last batch, the job proxy sends the body
`{"records": [], "last": {"missing": 0}}` with the next number. `missing` is the
number of records that it could not send. The server then takes no other batch of
the session.

The server takes the records and this end mark for at most 30 seconds after the
end of the phase, and only from the proxy session of the claim that ended the
phase. After that, the answer is 409 `claim-lost`. A batch with a request that
started after the end of the phase gets 400 `request-after-end`. Send the records
before that request again in a smaller batch with the same number.

The server refuses a whole batch and stores none of its records. For each refused
batch, it writes an audit entry with the action `runner.proxy-records.refused` in
the namespace of the pool. The entry names the reason, the claim and the job, and
never holds a value of the batch. For one runner, the audit log keeps the first
refusal of each window and counts the others in the next entry.

| Reason | Cause | Answer |
| --- | --- | --- |
| `batch-number` | the number is not from 0 to 49,999 in its shortest form | `invalid` |
| `body-too-large` | the body has more than 1 MiB | `invalid` |
| `body-decode` | the body is not valid JSON, has a field two times, or has a field name in another letter case | `invalid` |
| `record-invalid` | the batch has no record or more than 1,000, or a field of a record is missing or not valid | `invalid` |
| `log-cap` | the batch passes a limit of the proxy log | `invalid` |
| `out-of-order` | the batch is not the next one | `invalid` |
| `end-mark` | an end mark has records, has no empty list of records, or has no number of missing records | `invalid` |
| `late` | the time after the end of the phase passed, or a request of the batch started after that end | `claim-lost` or `request-after-end` |
| `hash-mismatch` | a stored batch with the same number has other records | `conflict` |
| `log-refused` | the proxy log of the session does not take the batch, for example because it belongs to another session | `invalid` |

A runner with the isolation `process` cannot keep proxy rules. The server reads the
stored isolation of the runner on the handoff path, on the session path and on the
credential path. For a unit with proxy rules, each of them answers 403 with the code
`isolation-refused` and writes a denied entry with the same reason. Such a runner gets
no proxy handoff token, no session and no credential. The proxy rules of the namespace
count too. The server does not check the isolation when a runner claims the job.

The isolation is what the runner declares when it joins, and the allowlist of the pool
bounds it. The server cannot measure it. A host that you do not trust can declare
another kind. To keep such a declaration out, give the join token of a pool only to
hosts that you trust, and leave `process` out of the `isolation` of the pool.

Only a claim of a unit with proxy rules gets the upstream credential. For another
claim, the credential path answers 404 with the code `no-upstream`, and the denied
entry has the reason `no-proxy-rules`.

A proxy runs no step, so the proxy exchange refuses each `stepUser`, also a
valid one. It gets 400 with the code `invalid`, opens no session and writes one
`runner.session.refused` entry with outcome `denied` and the reason
`step-user-proxy`.

The source of a sweep and its finish are not part of this API. A session of a
sweep has no steps, no logs, no plan, no credentials and no finish.

## Errors of the protocol

Each answer with a status of 400 or more has the body
`{"code": "...", "message": "..."}`. The answer `version-unsupported` also has
the field `supported`.

| Code | Status | Meaning |
| --- | --- | --- |
| `invalid` | 400 | The request has a bad field, or its body breaks the rules of a request body. |
| `bad-proof` | 401 | The proof does not match, is too old, or repeats a nonce. |
| `key-expired` | 401 | The runner must join again. |
| `token-used`, `token-expired` | 401 | The join token or the handoff token cannot be used. |
| `wrong-session-kind` | 403 | The session is of another kind than the path needs. |
| `isolation-refused` | 403 | The unit has proxy rules, and the isolation of the runner cannot keep them. |
| `retired` | 403 | An administrator retired the runner. |
| `grant-lost` | 403 | The starter of the job is disabled, or no longer holds the action that starts the job. |
| `not-found` | 404 | The token, the pool or the claim is not known. For a handoff token, another token can have replaced it. |
| `no-upstream` | 404 | The pool has no upstream credential, or the unit of the claim has no proxy rules. |
| `claim-lost` | 409 | The claim is not live. The runner stops the work. |
| `conflict` | 409 | The request conflicts with the state of the server. |
| `source-not-ready` | 409 | The server still gets the code of the job. Wait for `Retry-After`. |
| `source-failed` | 409 | The code of the job never comes. `message` has the reason, and no step starts. |
| `profile-refused` | 403 | A rule stops the profiles of the job. The message names it. |
| `plan-stale` | 409 | The plan read an old state version, and the phase failed. Or the plan to apply is missing, redacted or not valid, and the runner stops the work. |
| `rules-not-renderable` | 422 | The server cannot use the stored proxy rules of the unit or its namespace. |
| `version-unsupported`, `version-ahead` | 426 | The release of the runner is outside the skew. |
| `too-large` | 413 | The recovery file is above the state upload limit. |
| `rate-limited`, `unavailable` | 429, 503 | Wait for `Retry-After`. |
