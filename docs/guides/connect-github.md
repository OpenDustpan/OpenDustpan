# Connect GitHub

This guide shows how to connect a namespace to GitHub with one GitHub App for
the whole installation. The operator registers the app one time and gives each
installation of the app to a namespace. A namespace administrator then makes a
connection and checks it.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

A connection of this kind holds no key. The key and the event secret of the app
belong to the installation. A connection names only the GitHub installation
that the operator gave to its namespace.

The paths in this guide start with `/api/dustpan/v1`. The pages in
`docs/reference/git-host-api.md` list each path with its action.

## What this release does

This release can register the app, assign installations, make connections and
check them. A check shows the GitHub account of the installation and the
capabilities of the connection. A connection can read the head of a branch or
a tag, and a file at a commit, in the repositories of the account of the
installation. A file is at most 2 MiB. The capability `files` is in the list
only when the installation has the permission to read the contents. A
connection with the auth kind `token` always lists it.

A connection with push access can also make commits on a branch, open, read and
close review requests (pull requests of GitHub), and delete the branch of a
review request that the write-back made. The capabilities `commit` and `review`
need the permissions in the section "Permissions of the app".

This release takes the deliveries of the webhook of the app and keeps a short
record of each one that it accepts (see "Webhooks and a federation"). The end of a
pull request updates the write-back job that waits for it. The server does not
compare commits or give tokens to runners. The answer of a check names, for each feature, the capabilities that
the feature needs and the connection does not have. GitLab is not supported
yet.

## One app for the installation, or one for each namespace

One GitHub App has exactly one webhook address and one webhook secret for all of
its installations. So the app belongs to the whole installation of the
server, and not to one namespace.

- **One app for the installation.** This is the default and the only kind in this
  release. The operator registers it. The operator gives each GitHub
  installation of the app to one namespace.
- **One app for each namespace.** A namespace can register its own app later. Its key
  and event secret then belong to the namespace. This option is not in this
  release.

## Permissions of the app

Set these repository permissions on the GitHub App, and accept them for each
installation:

| Permission | Level | What it allows | Capability |
| --- | --- | --- | --- |
| Metadata | Read | Reads the repository and its branches. GitHub gives it to each app. | all |
| Contents | Read | Reads the head of a ref and the files at a commit. | `files` |
| Contents | Read and write | Makes commits and branches. Deletes a branch of the write-back. | `commit` |
| Pull requests | Read and write | Opens, reads and closes review requests. | `review` |
| Commit statuses | Read and write | Sets the commit status of a review request. | `status` |

The capability `review` needs the write of the contents and the write of the
pull requests. A check lists the capability only when the installation has both
permissions and the connection has push access. When the app lacks the
permission to write the pull requests, the check does not list `review`, and the
feature that needs it shows `review` in `missing`. A person who changes the
permissions of the app must accept the new permissions on the installation in
GitHub, and then check the connection again.

For a review request call, the server asks GitHub for an installation token for
one repository, and nothing else. A call that only reads a review request gets a
token that reads the contents and the pull requests. A call that opens or closes
a review request, or deletes a branch, gets a token that writes both. The server keeps this token in memory until it is
near its expiry. A connection with the auth kind `token` uses its own token,
which needs the same permissions.

The server only closes a review request when its head is a branch of the
write-back (the name starts with `dustpan/`) in the repository of the base. It
only deletes such a branch, and never the default branch, a protected branch, or
a branch that an open review request has as its head or its base.

## What you need

The commands in this guide use these values:

- `$SERVER`: the public URL of the server, for example `https://dustpan.example`.
- `$TOKEN`: an access token with the action in each step.
- A console session of a person who holds the role installation operator, for
  the writes of Step 1, Step 2 and "Rotate the event secret".

The writes of the operator need a console session with a recent sign-in. An
access token gets 403 with the error code `mfa.fresh-step-required` for them.
You need no console for this: a local user can sign in over the API. To make
the first administrator and a local user, see
[Make the first administrator](first-administrator.md) and
[Local users with a password](local-users.md).

Sign in. The command keeps the session cookie in the file `session.txt`:

```sh
curl -c session.txt -X POST -H "Content-Type: application/json" \
  -d '{"userName":"alice","password":"<password>"}' \
  "$SERVER/api/dustpan/v1/sign-in/password"
```

Read the CSRF value of the session. It is the field `csrfToken`:

```sh
curl -b session.txt "$SERVER/api/server/session"
```

Put the value in `$CSRF`. Each write of the operator in this guide sends the
cookie, the header `X-Dustpan-Csrf` and the header `Origin` with the value of
`$SERVER`. The server refuses a write without them.

## Step 1: the operator registers the app

Make a GitHub App in GitHub. Download its private key (a `.pem` file) and note
its app ID. Make a long random event secret of at least 32 bytes:

```sh
openssl rand -hex 32
```

The caller needs the action `server:manage-git-host` on the installation. The
role installation operator has it. The caller also needs a console session with
a recent sign-in (see "What you need"). A request with an access token gets 403
with the error code `mfa.fresh-step-required`.

```sh
curl -b session.txt -X PUT "$SERVER/api/dustpan/v1/git-host-apps/github" \
  -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d "$(jq -n --rawfile key app.pem --arg secret "$EVENT_SECRET" \
        '{appID:"12345", apiAddress:"https://api.github.com", privateKey:$key, eventSecret:$secret}')"
```

The request needs all four fields. The server answers 201 the first time,
and 200 for a replacement. The answer shows that the key and the event secret
are set, with a set ID and a creation time. It never shows their values. It also
shows the `hookID`.

Rules for the registration:

- The event secret has at least 32 bytes. The server does not store an empty
  secret.
- The API address uses `https`. For GitHub Enterprise Server, give the address
  of its API, for example `https://git.example.com/api/v3`.
- The server refuses an address that is not public: loopback, private,
  link-local and the metadata addresses of cloud providers. This check runs when
  you set the address and again at each call. To allow the range of a GitHub
  Enterprise Server on a private network, set `--git-host-allowed-ranges`
  (`DUSTPAN_GIT_HOST_ALLOWED_RANGES`) to its range, for example
  `10.20.0.0/16`. A range opens private-network addresses only (RFC 1918 and
  unique local). It must have at least 8 bits for IPv4 and 32 bits for IPv6.
  The server refuses loopback, link-local, metadata, unspecified and multicast
  addresses also inside a range. When you run the components in separate
  processes, set the ranges on the `api` and on the `worker` processes: the
  worker gets the code of a job from the Git host.
- A replacement keeps the `hookID`. To change the key, the event secret, the
  app ID or the address, send all four fields again. Send `If-Match` with the
  version that you read to make sure that no one else changed it. To change the
  event secret with no lost delivery, follow "Rotate the event secret".
- A console session needs a recent sign-in for this change. An access token gets
403 with the error code `mfa.fresh-step-required`.

The server stores the key and the event secret sealed with a key of the
installation. A backup holds them sealed.

## Step 2: the operator gives an installation to a namespace

Install the app in a GitHub organization or account. GitHub gives the
installation an ID. Give it to a namespace:

```sh
curl -b session.txt -X PUT "$SERVER/api/dustpan/v1/git-host-installations/67890" \
  -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"namespace":"acme"}'
```

Only the operator can do this. A namespace administrator cannot. A console
session needs a recent sign-in for this change. A request with an access token
gets 403 with the error code `mfa.fresh-step-required`. One
installation belongs to one namespace. To move it, send the request again with
another namespace. The connections of the old namespace stop at their next use.
To end the assignment, send `DELETE` to the same path. The map of
installations to namespaces is data of the installation. A backup of one
namespace does not hold it. A restore changes it only when the caller holds
`server:restore-access`. Any other restore keeps the current map.

Read the map with `GET /git-host-installations`. The list is in the order of the
installation IDs as numbers.

## Step 3: a namespace administrator makes a connection

The caller needs the action `namespace:manage-git-host-connections` on the
namespace. The role admin has it.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST "$SERVER/api/dustpan/v1/namespaces/acme/git-host-connections" \
  -H @- -H "Content-Type: application/json" \
  -d '{"kind":"github","auth":"app","installationID":"67890","push":false}'
```

The answer has the ID of the connection, the app ID and the API address of the
registration, and the `hookID`. The first connection of a namespace is the
default connection.

The request has these rules:

- The installation must be one that the operator gave to this namespace. If
  not, the answer is 409.
- The request takes no key, no event secret, no API address and no app ID.
  These belong to the operator. A request with one of them gets 400.
- The answer is 409 when the operator has not registered the app.
- A namespace has one connection for each installation, and at most 50
  connections.
- The server checks at each use that the installation is still given to the
  namespace. If the operator moves it, the connection fails and the server writes
  an audit entry.

List the connections with `GET .../git-host-connections`. Read one with
`GET .../git-host-connections/{id}`. To make a connection the default, send
`POST .../git-host-connections/{id}/make-default`.

To delete a connection, send `DELETE .../git-host-connections/{id}`. The answer
is 409 for the default connection while the namespace has another connection.
Make another connection the default first. You can delete the only connection
of a namespace.

The answer is also 409 while the settings of a stack or a workspace name the
connection, or a job that has not ended names it. Change the code location in the
[settings of the stack or workspace](../reference/unit-settings-api.md), or wait
for the job. A [deleted stack or workspace](deleted-units.md) keeps its settings
until you purge it or its recovery window ends. Settings that name no connection use the default connection, and they
do not stop the delete.

## Step 4: check the connection

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X POST "$SERVER/api/dustpan/v1/namespaces/acme/git-host-connections/$ID/check" \
  -H @-
```

The server signs a short token with the key of the app, reads the installation
from GitHub, and asks GitHub for an installation token to prove that the
installation works. It asks for the smallest permission, read of the metadata,
and revokes the token after the call. It keeps no token. The answer shows:

- `account`: the ID and the login of the GitHub account, and the permissions of
  the installation as `scopes`.
- `capabilities`: what the connection can do in this release.
- `missing`: for each feature, the capabilities that the feature needs and the
  connection does not have.

Errors of a check:

| Answer | Cause |
| --- | --- |
| 404 | The connection named in the path was not found. |
| 409 | The operator did not give the installation to this namespace. Or the address of the app changed after its key was stored. Or the server cannot open the stored key. Or the address rules of the server refuse the address. |
| 422 | GitHub refused the credential. |
| 429 | The server limits the checks. It allows one check of a connection in 10 seconds, and 30 checks of an installation in a minute. The header `Retry-After` gives the wait time, at most 60 seconds. |
| 503 | GitHub did not answer, or limited the rate. Or the app used its budget of signed calls (see below): then the message says so and gives the wait. The header `Retry-After` gives the wait time when the server or GitHub gave one, at most 60 seconds. |

### The budget of the app

The server signs some calls with the key of the app: each check, each
installation token for a read or a write, and each read of an installation or
of the app. GitHub limits these calls for each app. So the server allows 80
signed calls of the app in a minute, which is 4,800 in an hour for one
instance, below the GitHub limit of 5,000. All installations and all
namespaces of the app share this budget. A call over the budget makes no call
to GitHub, and the request answers 503 with `Retry-After`.

The server keeps the installation tokens that it uses itself in memory, so most
of its reads and writes sign no call. The read of the source for a job is one of
them. The first use of a connection reads the installation. Then the server
signs one call for each repository and permission. It uses such a token until 4
minutes before the token expires, and at most 50 minutes after the first use of
the connection. It never gives such a token to a job.

Each step of a job that gets a token for its `git` commands gets a new one,
and the server signs one call for it. These steps and the reads of the source
use the same 80 calls. So about 80 such steps that start in one minute can use
the whole budget. A later step asks up to 5 times in at most 2 minutes. It fails
when it gets no token in that time. Then start fewer steps at one time, or start
the job again.

The server drops the tokens of a connection when GitHub refuses one, and when
the connection, its installation or the key of the app changes. When another
instance made the change, the server uses no older token. An old token stays in
its memory for at most 51 minutes after the first use of the connection.

A job that ends or is canceled does not end the token that its step got. The
token works until it expires, at most one hour after the step got it.

The budget lives in the memory of one instance: each instance keeps its own
budget. With several instances, the app can sign 80 calls in a minute in each
instance, and the sum can pass the GitHub limit of 5,000 in an hour. An
operator who runs several instances and embeds the server sets a lower
`PerApp` with `WithGitHostCheckLimits`, so that the sum of the instances
stays below 5,000 in an hour. The server has no flag for these limits.

A write-back uses this budget too:

| Step | Signed calls at most, without a retry |
| --- | --- |
| The start of an edit | 2 |
| The delivery as a direct push | 3 |
| The delivery as a review request | 4 |
| A read of the values of an edit | 2 |
| The read of the review request after a delivery | 2 |

A step signs this number of calls when it is the first use of the connection. It
signs fewer calls when the server still has the tokens of an earlier step.

In each minute, one connection has 5 starts, 5 reads and 5 deliveries on each
instance. Together they use at most 40 of the 80 calls when no call needs a retry.
The reads of the review requests are not in this number. A retry and the cleanup of a job need more calls. A delivery that starts again
after it began its commit first looks for that commit, which also needs more. So several busy namespaces
together can still use up the budget.

- A start or a read then answers 503 with the code `git-host.app-budget-spent`. The
  message names the limit and gives a wait of at most 60 seconds. After the wait, a
  start can need one more retry, because it can need two calls.
- A delivery waits in the queue, also when its connection had 5 deliveries in the
  last minute. The job is `dispatched` with the wait reason `git-host-budget`, and
  the server log has a line with the job and the wait. The server takes the job
  again without help. You can cancel the job while it waits. Until the job ends,
  its stack or workspace accepts no other change.

The wait for the budget uses no try of a delivery. When GitHub does not answer, a
step of a delivery makes at most 5 tries. Then the job fails with the reason "the
Git host did not answer after 5 tries". A direct push can end with the reason that
its commit can be on the branch. Then search the branch for the trailer of the job
before you send the edit again. A namespace cannot leave the shared budget in this
release, because the installation has one app.

When one namespace uses the budget, the other namespaces wait too. A refused
check writes a warning to the server log with the namespace, the connection
and the wait. To find the namespace that uses the budget, read that log line
and the audit log of the installation for the check entries, the write-backs
and the reads of each namespace. To stop it, delete the grant that lets the
principal check the connections, or end the assignment of the installation
to the namespace (see "Step 2: the operator gives an installation to a
namespace").

The check takes no `Idempotency-Key`. A retry is safe.

### A person cannot change the repository of a workspace

A person can manage one stack or workspace and have no right on the Git host
connections. When that person sets another repository in the settings, the
answer is 403 with the code `access.denied`:

```text
forbidden: you need the action namespace:use-git-host-connection on this namespace for the field codeLocation.repository: ask a person with the action namespace:manage-access on the namespace, for example an administrator, to grant it to you
```

The connection of the namespace decides which repositories the server can read,
and the write-back uses the branch. So a change of the repository, the
connection or only the branch needs the right to use a connection, also when
the settings name no connection and when the namespace has none yet. A reset of
the settings that clears a connection, a repository or a branch needs the right
too. A change of only the directory or the runner pool needs no such right, and
a reset of settings that name none of the three fields needs no such right. The
answer names the field that needs the action and no connection that the request
names.

Do one of these steps:

- An administrator of the namespace makes the change. The person can then
  change the directory without the action. A request with an `Idempotency-Key`
  still needs the action when its body has a repository, a connection or a
  branch.
- An administrator gives the person a role on the namespace that has
  `namespace:use-git-host-connection`. The built-in role `maintainer` has it,
  with the other actions of that role on the whole namespace. To give only this
  action, an administrator of the installation first makes a role with it. See
  [Roles and grants](roles-and-grants.md).

## Safety rules

- No answer holds a private key, an event secret or a token.
- An audit entry holds only that a secret is set, never its value.
- The server sends the key only to the API address of the registration. It
  seals the key together with a digest of that address, so the key opens only for
  that address. It also refuses to open a connection when the address and the
  stored digest do not match.
- Each write takes the header `Idempotency-Key`, and a retry with the same key
  and the same body answers the first answer.

## Webhooks and a federation

A GitHub App has one webhook address for all of its installations. The address
is `https://<stable-host>/webhooks/<hook ID>`. The `<hook ID>` is the `hookID`
of the registration (see Step 1). In the settings of the GitHub App:

1. Set the webhook URL to that address.
2. Set the content type to `application/json`.
3. Set the webhook secret to the event secret of the registration.
4. Keep the check of the TLS certificate on.
5. Subscribe to the event "Pull requests". GitHub sends the event `ping` when
   you save the webhook, and the server accepts it.

The route needs no sign-in. The signature of the delivery is its credential:
the server checks the header `X-Hub-Signature-256` against the event secret of
the registration. The value of the header is `sha256=` and the hex form of the
HMAC-SHA256 of the raw body, with the event secret as the key. The server never
reads the older header `X-Hub-Signature`. A delivery also needs the header
`X-GitHub-Event` with the event name, and the header `X-GitHub-Delivery` with a
UUID. GitHub sets all three headers.

### The answer

The server answers 204 with no body for each delivery: one that it accepts, and
one that it refuses for any reason. The headers are the same too. So no answer
tells a sender why a delivery was dropped, and a sender that guesses hook IDs
learns nothing. A request with another method than `POST`, or to another path
under `/webhooks/`, gets the same answer for every hook ID. A body of more than
2 MiB is not read further and counts as refused. During maintenance mode the
server answers 503 with `Retry-After`, and writes nothing. GitHub does not send
a failed delivery again on its own. A person sends it again.

### What the server does with an event

| Event | What the server does |
| --- | --- |
| `ping` | Nothing |
| "Pull requests" with the action `closed` | It reads the pull request from GitHub for each write-back job of the namespace that waits for this pull request number. It records the merge or the close in the job. |
| "Pull requests" with another action | It keeps a receipt and does nothing more |

The event is only the reason to read. What GitHub answers decides, so an event
cannot report a merge that did not happen. A read that fails is tried again.

GitHub can still show an open pull request for a moment after it sends the event.
The server then reads one time more.

You can rename a repository while a job waits. So the server also reads the pull
request when an event names a different repository and the number is the same. It
does at most 5 such reads in one minute for a namespace, because each person who can
close a pull request in one of your repositories can cause them. The server tries an
event above this limit again later.

An event can get lost, for example while the server is down or in maintenance mode.
So each server also reads the pull requests of all waiting write-back jobs when it
starts, after a maintenance, and after a time in which its store did not answer. It
starts one read each 12 seconds, so that the other work keeps its share of the calls
to GitHub. With 100 waiting jobs, this takes 20 minutes. The server looks at its state
each 30 seconds, so it can miss a shorter maintenance. The server log has a warning when
events can get lost.

A connection with a token gets no events. A job of such a connection can show an old
state until the server starts again, or until a person cancels the job.

### Find a lost delivery

The answer 204 shows as a success in the delivery list of GitHub, also when the
server did not keep the delivery. This is true for the reasons `other` (for
example, a store that does not answer) and `receipts-full`, and for each other
reason in the table below. The 503 of maintenance mode is the only failure that
GitHub shows. To find the deliveries that the server lost:

1. Read the metric `dustpan_git_host_event_rejected_total` and the audit
   entries `git-host-event:receive` with the outcome denied. Note the time of
   each entry with the reason `other` or `receipts-full`, and the time of each
   503 in the maintenance window.
2. In the GitHub App, open "Advanced" and then "Recent Deliveries". Find the
   deliveries from the same times.
3. Select each delivery and select "Redeliver". The server accepts it again,
   because a refused delivery leaves no receipt. A delivery that the server
   accepted is a `duplicate` for 24 hours and the server drops it.

GitHub keeps the recent deliveries for a limited time. Do step 2 and step 3
soon after the fault ends.

The operator reads the reason in two places:

- The metric `dustpan_git_host_event_rejected_total` counts each refused
  delivery by reason (see "Metric").
- The audit log of the installation gets one entry for each reason in one
  minute: the action `git-host-event:receive`, the outcome denied and the reason
  class. The entry of the next minute carries the count of the deliveries that
  had no entry of their own. An entry never holds a header, a body, a hook ID or
  a signature.

The reasons are:

| Reason | What it means | What to check |
| --- | --- | --- |
| `unknown-hook` | The hook ID is not the one of the registration | Compare the webhook address in GitHub with `hookID` |
| `no-registration` | The server has no registration | `GET /api/dustpan/v1/git-host-apps/github` |
| `signature` | The signature matches no event secret that is valid now | Compare `eventSecret.setID` and `oldSecretEndsAt` with the secret in GitHub |
| `too-large` | The body is more than 2 MiB | Not a delivery of GitHub |
| `malformed` | The body is not valid, or has no installation, repository, pull request number or sender. Or the header `X-GitHub-Event` names another event than the body. Or the header `X-GitHub-Delivery` is not a UUID | Open the delivery in GitHub and read the body |
| `unsupported` | The event or its action is not one that the server uses. The server uses `ping` and the pull request actions `opened`, `reopened`, `synchronize` and `closed` | Subscribe to "Pull requests" only |
| `duplicate` | The delivery ID, or the body, came in the last 24 hours | None: a person redelivered it from GitHub, or someone sent the same body again |
| `not-assigned` | No installation of the map owns the installation of the event | `PUT /api/dustpan/v1/git-host-installations/{installation_id}` |
| `not-primary` | The namespace of the installation has its primary installation in another member of the federation | `GET /api/dustpan/v1/components` |
| `secret-not-opened` | The server cannot open the stored event secret, for example after a change of the address | Register the app again (Step 1) |
| `receipts-full` | The record of accepted deliveries holds 100000 rows | Wait: a row ends after 24 hours |
| `already-handled` | The server started an operation for this event before, and no longer holds the receipt. The receipt ends after 24 hours or at a restore. The delivery starts nothing, also when that operation failed | Make a new event: push again, or close and reopen the pull request |
| `other` | Any other failure, for example a store that does not answer | Read the server log |

### The record of a delivery

For each accepted delivery the server keeps a receipt for 24 hours: the delivery
ID, a digest of the body, the installation, the event kind, the repository and
the pull request number. The receipt only marks the event as
taken, and the server reads the object from GitHub before it changes a record. The
receipt is not state: a restore leaves the table empty. A redelivery from GitHub
keeps its delivery ID, so the server drops it. A body that is sent again with a
new delivery ID is dropped for the same 24 hours, because the delivery ID is not
under the signature.

The check for a repeat covers 24 hours only. GitHub signs no timestamp. A person
who holds a signed delivery, for example from a leaked log, can send it again
and the server accepts it again after the receipt ends, 24 hours later. An event
that started an operation starts no second one: the server refuses it with the reason
`already-handled` as long as it keeps the operation. This is true also when the
operation failed, so a redelivery does not try it again. Keep the logs of your reverse proxy private and rotate the event
secret if a signed delivery leaks.

### Rotate the event secret

GitHub needs a moment to hold a new secret, so the server accepts the old secret
and the new one for up to 7 days. Do these steps in order:

1. Make a new event secret:

   ```sh
   openssl rand -hex 32
   ```

2. Send the registration again with the new secret, as in Step 1. Send all four
   fields.

   ```sh
   curl -b session.txt -X PUT "$SERVER/api/dustpan/v1/git-host-apps/github" \
     -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
     -H "Content-Type: application/json" \
     -d "$(jq -n --rawfile key app.pem --arg secret "$NEW_EVENT_SECRET" \
           '{appID:"12345", apiAddress:"https://api.github.com", privateKey:$key, eventSecret:$secret}')"
   ```

   The answer has the field `oldSecretEndsAt`: the end of the window, in Unix
   milliseconds. The field is not in the answer when no window is open.
3. Set the new secret in the webhook settings of the GitHub App.
4. Cause a new event in GitHub, for example open a pull request. Do not use a
   redelivery in "Recent Deliveries": the server drops a delivery ID or a body
   that it saw in the last 24 hours as `duplicate`, and writes no entry for
   the secret. A delivery that the new secret signs writes no extra entry.
   Each new delivery that the old secret signs writes the audit entry
   `git-host-app:event-accepted-old-secret`.
5. When no entry of the old secret is new, end the window:

   ```sh
   curl -b session.txt -X POST \
     -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
     "$SERVER/api/dustpan/v1/git-host-apps/github/confirm-rotation"
   ```

   The answer is 200 with the registration, and it has no `oldSecretEndsAt`. It
   is 409 when no window is open. After this call, a delivery that the
   old secret signs is refused with the reason `signature`. The route needs
   the action `server:manage-git-host` and, in a console session, a recent
   sign-in.

Rules for the window:

- The window ends at `oldSecretEndsAt` also when you do not call the route. At that
  time the old secret stops, with no entry.
- A second change of the event secret in the window drops the secret that was
  oldest. The server holds two secrets at most.
- A registration with the same event secret keeps the window as it is.
- A change of the API address ends the window at once, because the old secret
  opens only for the address that it was sealed for.
- A restore brings the window back with the registration.

### A federation

Use an address with a stable host name that every member of a federation
accepts, for example a name with DNS failover or a global load balancer. Do not
use the host name of one member. Then a promotion does not change the address
that GitHub stores. A member that receives an event for a namespace that another
member owns answers 204 and drops the event (the reason `not-primary`), and the
poll of each feature catches the change.

## Metric

`dustpan_git_host_connection_refused_total` counts the connections that the
server refused to open. Its label `reason` is `installation-not-assigned`,
`address-changed`, `no-registration`, `key-not-opened`, `address-refused`
or `other`. Alert when it grows: the
operator moved an installation, or the registration changed.

The server checks the API address again at each call, because its name can
resolve to another address later. This metric does not count such a refusal. When
the server gets the code of a job, the refusal is an entry in the audit log of
the namespace: the action is `source:fetch`, and the reason ends with
`api-address-refused`. The `host` of the entry is the host of the repository, not
the host of the API. Ask the operator to change the address or the allowed
ranges.

`dustpan_git_host_event_rejected_total` counts the deliveries of the webhook that
the server refused. Its label `reason` is one of the reasons in the table of
"Webhooks and a federation": `unknown-hook`, `no-registration`, `signature`,
`too-large`, `malformed`, `unsupported`, `duplicate`, `not-assigned`,
`not-primary`, `secret-not-opened`, `receipts-full`, `already-handled` or `other`. No label holds a
hook ID, an installation or a repository. Alert on `signature` after a rotation,
and on `unknown-hook` when the address of the webhook changed.
