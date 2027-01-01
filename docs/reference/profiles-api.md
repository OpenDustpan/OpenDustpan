# Profiles API

A profile is a named set of config values and secrets in one namespace. This
page describes the routes that create, read, list, change and delete
profiles, the routes that open a profile and read the open session, and the
routes that attach a profile to a unit, a collection or a namespace. No tool
reads a profile through these routes
yet. A client that manages profiles, for example a script or the console,
uses this API.

The paths of the API start with `/api/dustpan/v1`. Each path in this page is
relative to `/api/dustpan/v1/namespaces/{namespace}`.

## Paths

| Method and path | Action, on | Answer |
| --- | --- | --- |
| `GET /profiles` | `profile:read`, the namespace | One page of the profiles of the namespace |
| `POST /profiles` | `profile:write`, the namespace | The new profile, with revision 1 |
| `GET /profiles/{profile}` | `profile:read`, the profile | The profile |
| `DELETE /profiles/{profile}` | `profile:manage`, the profile | No body. A soft delete |
| `GET /deleted-profiles` | `profile:read`, the namespace | One page of the deleted profiles of the namespace |
| `POST /profiles/{profile}/restore` | `profile:manage`, the namespace. Also `profile:open` on the namespace when the newest revision has an [execution block](#execution) | The restored profile. `{profile}` is the `prf-` ID |
| `GET /profiles/{profile}/settings` | `profile:read`, the profile | The settings of the profile |
| `PATCH /profiles/{profile}/settings` | `profile:manage`, the profile | The settings after the change |
| `GET /profiles/{profile}/revisions` | `profile:read`, the profile | One page of the revisions, newest first |
| `POST /profiles/{profile}/revisions` | `profile:write`, the profile | The profile, with the new revision |
| `GET /profiles/{profile}/revisions/{revision}` | `profile:read`, the profile | The document and the entries of one revision. `revision` is a number, `latest` or a tag. |
| `POST /profiles/{profile}/rollback` | `profile:write` | The profile, with the new revision. A save of the document of an earlier revision |
| `POST /profiles/{profile}/revisions/{revision}/retract` | `profile:manage` | The retracted revision |
| `GET /profiles/{profile}/diff` | `profile:read`, and `profile:open` with `showSecrets` | The change of the text and of each secret path between two revisions |
| `GET /profiles/{profile}/tags` | `profile:read` | The tags of the profile: `latest` first, then the other tags by name |
| `GET /profiles/{profile}/tags/{tag}` | `profile:read` | One tag and the revision that it names |
| `PUT /profiles/{profile}/tags/{tag}` | `profile:write` | Creates or moves the tag. The answer is the tag |
| `DELETE /profiles/{profile}/tags/{tag}` | `profile:write` | No body |
| `GET /profiles/{profile}/labels` | `profile:read` | The labels of the profile |
| `PATCH /profiles/{profile}/labels` | `profile:write` | Changes the labels. The answer is the labels |
| `GET /profile-labels` | `profile:read` | Each label key of the live profiles of the namespace, with its values |
| `POST /profiles/{profile}/open` | `profile:open`, the profile and each profile that it imports | The session ID and its end. Never a value |
| `GET /profile-sessions/{session}` | `profile:open`, the profile that the session opened | The values of the session, with the secrets |
| `GET /profile-attachments` | `profile:read`, the namespace | One page of the attachments of the namespace |
| `POST /profile-attachments` | `profile:attach` and `profile:open`, the profile, and `unit:manage`, the object | The new attachment |
| `GET /profile-attachments/{attachment}` | `profile:read`, the profile | The attachment |
| `DELETE /profile-attachments/{attachment}` | `profile:attach`, the profile, and `unit:manage`, the object | No body |
| `POST /profile-attachments/{attachment}/reauthorize` | The actions of the attach | The attachment, with the caller as its authority |

A write or a delete does not need `profile:read`. A caller with only
`profile:write` can save a revision, and a caller with only `profile:manage`
can delete a profile.

The message of a refused write can name a part of a stored document or another
profile. A caller with no `profile:read` gets the same status and code, but the
message has no such name. It says that names are left out and that
`profile:read` shows them. For a restore, this is `profile:read` on the
namespace. There is one exception: a rollback with a refused import or read
answers 403, see [Rollback](#rollback). A refused create still names the parts
of the document that the caller sent. The message of a refused open is the same
for each caller. It can name a path of the profile, and a profile that it
imports.

The built-in roles give `profile:read` to each role that holds
`namespace:read`. The role `admin` holds all the profile actions.

The object of an action on one profile is `profile/<namespace>/<prf-ID>`. The
server checks the action with the grants on the profile, on its profile
folder (the first segment of a name with two segments), on the namespace and
on the installation. So a grant on the namespace gives the action on each
profile of the namespace. A grant on one profile names its ID, so a rename
keeps the grant, and a grant on a deleted profile gives nothing. A grant on
the folder `payments` (`profile-folder/<namespace>/payments`) gives the action
on each profile whose name starts with `payments/`. To give a grant on one
profile or one folder, see
[Roles and grants](../guides/roles-and-grants.md).

A list and a create act on the namespace. A caller with a grant on one profile
only gets 403 on `GET /profiles`: it reads the profile by its name or its ID.
A caller with no access gets 403 for a profile that does not exist too. A
caller that holds `profile:read` on the namespace gets 404 for it.

## Create, save and read a profile

The body of a create and of a save is one JSON object. The YAML document is a text in
the field `document`. A create needs `name` too. The field `reason` is optional.

These commands keep the document in a file and use `jq` to put it into the body:

```sh
cat > web.yaml <<'YAML'
schemaVersion: 1
values:
  region: eu-west-1
  db:
    readPassword: { $secret: "<password that reads>", $access: read }
    writePassword: { $secret: "<password that writes>", $access: write }
YAML

jq -n --rawfile document web.yaml '{name: "web", document: $document}' |
  curl -s -X POST -H @/dev/fd/3 -H "Content-Type: application/json" \
    -d @- "$SERVER/api/dustpan/v1/namespaces/acme/profiles" 3<<HEADERS
Authorization: token $TOKEN
HEADERS
```

The answer is 201 with the profile. Read its newest revision to get the document back
with the IDs that the server made. The header `ETag` of the answer is the tag of this
revision:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -D headers.txt -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/profiles/web/revisions/latest" > revision.json
jq '.entries, .warnings' revision.json
jq -r .document revision.json > web.yaml
ETAG=$(sed -n 's/^[Ee][Tt][Aa][Gg]: //p' headers.txt | tr -d '\r')
```

A secret is now a `$sealed` text with an `$id`. Keep both lines when you edit the file.
A save needs the tag, with its quotes, in `If-Match`. Take the tag from the same read as
the document, and not from a later read. Then the save answers 412 when another person
changed the profile after your read, and their change stays. See
[Concurrency](#concurrency):

```sh
jq -n --rawfile document web.yaml '{document: $document, reason: "Change the region"}' |
  curl -s -X POST -H @/dev/fd/3 -H "Content-Type: application/json" \
    -H "If-Match: $ETAG" -d @- \
    "$SERVER/api/dustpan/v1/namespaces/acme/profiles/web/revisions" 3<<HEADERS
Authorization: token $TOKEN
HEADERS
```

## Names and IDs

`{profile}` is the name of the profile or its ID. An ID starts with `prf-`
and never changes. A name has one or two segments of `a-z`, `0-9`, `.`, `_`
and `-`, joined with `/`, and at most 100 characters. The first segment of
two is the folder of the profile. A name never starts with `prf-`.

Write a name of two segments as one escaped path segment:
`payments%2Faws-prod`. The path `payments/aws-prod` answers 404. The ID
always works. A reverse proxy that decodes `%2F` before the server breaks
the names of two segments, so use the ID behind such a proxy.

## The document

A revision holds one YAML document. The top-level keys are
`schemaVersion` (required, 1), `description`, `imports`, `providers`,
`rotators`, `values`, `exports`, `checks` and `execution`. Any other key answers
400.

`values` is a tree of maps, lists and scalars. A map whose keys start with
`$` is an entry:

| Key | Meaning |
| --- | --- |
| `$value` | A plain value |
| `$secret` | A secret in plain text. The server seals it and stores `$sealed` in its place. |
| `$sealed` | A sealed secret. Only the server writes it. |
| `$final` | `true` or `false` |
| `$neverStore` | `true` or `false`. It needs `$secret` or `$sealed`. |
| `$access` | `read` or `write`. It needs `$secret` or `$sealed`. See [Access of a secret](#access-of-a-secret). |
| `$allowUntrustedPreviews` | `true` only. It needs `$access: read`. See [Flags](#flags). |
| `$allowReviewUnitApplies` | `true` only. It needs `$access: write`. See [Flags](#flags). |
| `$id` | The stable ID of the entry. Only the server makes it. |
| `$type` | A map with the `kind` of the value |
| `$description` | Text for people |

A block of `providers` or `rotators` cannot have the key `neverStore` yet. A
create or a save of a document with this key answers 400, also when its value is
`false`. The key would mark each output of the block, and no open reads it. A
rollback to a revision with this key answers 400 too. A save that takes the key
from a stored block is a routing change, so it needs `profile:open`.

A key under `values` is never empty. A map in a list or in
a `$value` does not hold two forms of one key, such as `1` and `0x1`. A document has no `!!binary` value: write
the base64 text with no tag. An entry holds exactly one of `$value`,
`$secret` and `$sealed`. A key that
starts with `$` is allowed only under `values`. In `providers`, `rotators`,
`exports`, `checks` and `imports`, such a key answers 400: put the secret in
`values` and read it with `${ values.<path> }`. The `use` of a provider block
is plain text: an expression there answers 400, also in a rollback to an older
revision that has one. The
server writes the document again from its tree when the document has a
`$secret` or an entry with no ID. Each value and the order of keys stay. The
spacing and the quotes can change, and a folded text (`>`) becomes a literal text
(`|`). Comments stay, but one in an empty map or list, or beside a tag with no
value, can go, and one in a nested list can move. The server refuses a text that it
cannot write again with the same values, for example a `|+` text at the end of
`values` with a comment after it. Write such a text in double quotes.

A `$secret` with no quotes cannot have a comment on its line. In `$secret: a #b`, YAML
reads `#b` as a comment, so the server refuses the save. Write a secret that holds
` #`, or that starts with `#`, in double quotes. Also write an empty secret as `""`. Outside
quotes and `|`, a line that starts with `#` is a comment and stays in the stored
text. So write a secret of more than one line in double quotes or after `|`.

A document has at most 256 KiB, with the IDs that the server adds. It has at most
4,096 leaves in `values`, a depth of 32 levels, 64 provider blocks, 16 rotator
blocks and 32 imports. The path of a value, its keys with a dot between them, has at
most 512 bytes. A namespace has at most 1,000 profiles. An answer with status 422
names the limit. For a path, it also gives the line and the start of the path.

### Access of a secret

`$access` says which jobs can get a static secret:

| `$access` | The read of a revision shows | Who can get it |
| --- | --- | --- |
| `read` | `read` | A plan |
| `write` | `write` | An apply |
| No key | `read+write (default)` | A plan and an apply |

A value that an expression computes has the access that every secret it reads
allows, directly or through other expressions. It has no `access` when it reads
no secret, and it never has a flag. The read of a revision can show two more
values for it:

| The read of a revision shows | Meaning |
| --- | --- |
| `none` | The expression reads a `read` secret and a `write` secret. No job can get the value |
| `unknown` | The expression reads a value that this document does not hold, for example from an import, or a map with a later expression. The read of a revision resolves no import |

The server does not decrypt a secret for a job that cannot get it. It leaves out each
file that needs such a secret, and names it in the log of the step and in the audit entry
of the open, in the change `withheld`. No job of a workspace starts when a variable in
`exports.opentofu` needs a secret with `$access`. See [Give a profile to the
jobs of a workspace](../guides/profiles-in-jobs.md#secrets-for-a-plan-or-an-apply).

`$access` does not limit a person: a person with `profile:open` sees every secret.

When a profile has a `write` secret and a secret with no access, the read of a
revision has a warning, for example `3 entries have no access. Plans receive
them.`

### Flags

A flag lets a secret go to a job that would not get it:

| Flag | Where | What it allows |
| --- | --- | --- |
| `$allowUntrustedPreviews: true` | A secret with `$access: read` | The plan of an untrusted ref gets the secret |
| `allowUntrustedPreviews: true` | A block of `providers` | The plan of an untrusted ref uses the login |
| `$allowReviewUnitApplies: true` | A secret with `$access: write` | The applies of a review unit get the secret |

Today a flag is a record only: a plan of an untrusted ref opens no profile, and no
review unit applies on a runner.

The server judges nothing about the secret. Before you set a flag, make sure
that the code of a stranger can hold the secret.

These changes need `profile:manage` as well as `profile:write`. Of the built-in
roles, `admin`, `account-administrator` and `site-administrator` hold both:

- You set or clear a flag, or save a document without an entry or a block that
  had one.
- You put a `$sealed` text into an entry with a flag, and the entry did not hold
  that text before. A new `$secret` needs no `profile:manage`.
- You change a block with a flag, or a value that the block reads.

The rule applies to a create, a save, a rollback and a tag move. Without the
action, the answer is 403 with the error code
`profile.flag-change-needs-manage`. The audit log has one entry for each flag
that a change sets or clears, and an entry with the outcome `denied` for each
refusal. Both have the action `profile:manage`. Read them with
`GET /api/audit/entries?organization=<namespace>`, see
[Audit log](../guides/audit-log.md). The entry of a refusal names the profile, but not
the flag.

A block with a flag reads only values of its own document. The save answers 400
when an input reads an import, another block, `$env`, a value that the document
does not hold or a secret with `$access: write`, directly or through other
expressions. It also answers 400 when an expression reads a later one: move the
other one up. The save reads the names `providers`, `rotators`, `imports`,
`profiles` and `context` in a quoted text of the block as reads too.

### IDs of entries and login blocks

A save writes an ID into each entry map that has none, as `$id`, and into each
block of `providers`, as `id`. The ID starts with `ent-`. A plain value with no
entry map has none.

Keep the `$id` line when you rename or move an entry: the ID then stays. An
entry with no `$id` is a new entry, also when it has the name of an earlier
entry. A rollback brings back the IDs of the earlier revision.

An ID that the newest revision does not hold, or that a document holds two
times, answers 400. For a new entry, write no `$id`, and the server makes one. For an
entry with a `$sealed` text, put its own `$id` back: read the profile again to get it. A
save of a `$sealed` text with no `$id` needs `profile:open`, see
[Routing changes](#routing-changes).

To copy a document to another profile, delete each `$id`, each `id` of a block of
`providers`, and write each secret as a new `$secret`. A copy with a flag needs
`profile:manage`.

The read of a revision gives the two flags for each entry, `id` for each entry map, and
`access` for each secret and each expression that reads one. It gives `loginBlocks` with the `name`, the `id` and the flag of each block of
`providers`, and `warnings` with a `kind` and a `message`.

## Execution

`execution` holds the image, the commands and the timeouts for the jobs of a
stack or workspace. A stack or workspace uses the block when its settings select
the profile. See [Execution settings](unit-settings-api.md#execution-settings).
No runner of this version starts a container, so a start with a block that has
an `image` is refused.

```yaml
execution:
  image: registry.example/tofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  commands:
    plan:
      - name: plan
        role: tool
        phase: plan
        args: [tofu, plan, -out=plan.bin]
        timeout: 30m
  timeouts:
    plan: 1h
```

| Key | Value |
| --- | --- |
| `image` | A registry host, a path and a digest, in small letters. A tag can stand before the digest. A tag alone answers 400, because a tag can move |
| `commands` | A list of commands for each of `plan`, `apply`, `refresh` and `destroy` |
| `timeouts` | A duration from `1m` to `24h` for each of the phases `plan` and `apply` |

A command has the keys `name`, `role` (`hook` or `tool`), `phase` (`plan` or
`apply`), `args`, `env`, `dir`, `timeout`, `allowFailure` and `outputs`. The
commands of `plan` are for the phase `plan`, and those of `refresh` for the
phase `apply`. The commands of `apply` and `destroy` need at least one command
for each of the two phases.

An output in a block has a `kind` and a `path`. It cannot name a program, as the
default steps of OpenTofu do for `plan-display`. A block that declares only
`plan-apply` gives a job that has no readable plan. To get one, write it to a file
in a step and declare the file as `plan-display`. That file is in the checkout as
plain text, and it can hold secret values.

- Any other key answers 400. So a block cannot set a runner pool, an
  identity, the network, a credential or a `$secret`.
- A value cannot hold `${`, so a command never gets a secret of the profile as
  text.
- A value cannot hold a hidden character, for example an escape character or
  a character that changes the direction of the text. Line breaks and tabs are
  allowed.
- The `timeout` of a command is from `1s` to `24h`.
- A folded text (`>`) in this block that changes when the server writes it for a
  job answers 400. Use `|` or quotes.
- The block has at most 64 KiB. The size is that of the block as the server
  writes it as YAML, which can be more than the size of your text. A larger
  one answers 422. The other parts of the profile do not count.
- A change of the block needs `profile:open` as well as `profile:write`,
  because a command can send the secrets of its job to another place. See
  [Routing changes](#routing-changes).
- A restore of a deleted profile needs `profile:open` as well as
  `profile:manage` when the newest revision has a block.
- An import does not give its block to the profile that imports it.
- The name of a command is not secret. The job and its log show it to each
  person who can read the job. Do not write a secret in a name.

### Expressions

A text in `values` can compute a value: the server computes the part between `${` and
`}`. The part is an expression of the [Expr language](https://expr-lang.org/). It reads
the values above it in the document and the values of the imports:

```yaml
schemaVersion: 1
values:
  db:
    host: db.example.com
    password: { $secret: "<password>" }
  url: "postgres://${ values.db.host }:5432/app"
  login: '${ "app:" + values.db.password }'
```

`login` reads a secret, so an open session marks it as a secret too. The read of a
revision computes no value: it shows the `access` of `login`, and `secret` is `false`.

## Exports

`exports` says what each consumer of the profile gets. It holds the keys
`variables`, `files`, `pulumi`, `opentofu` and `proxy`. Any other key
answers 400.

| Key | Consumer |
| --- | --- |
| `variables`, `files`, `pulumi`, `opentofu` | The launcher of a run command or a step |
| `proxy` | The job proxy only |

The launcher never gets `proxy`, and the job proxy gets only `proxy`. So a
credential in `proxy` never reaches the job.

`proxy` is a map from a credential name to a credential. A credential name
has 1 to 63 characters of `a-z`, `0-9`, `_` and `-`, and starts with a
letter or a digit. `proxy` holds at most 64 credentials. Each credential has
a `type` and exactly the fields of its type:

| `type` | Fields |
| --- | --- |
| `header` | `name`, `value` |
| `basic` | `user`, `password` |
| `query` | `name`, `value` |
| `client-certificate` | `certificate`, `key` |
| `ca` | `certificates` |

```yaml
values:
  grafana:
    token: { $secret: glsa_example }
exports:
  proxy:
    grafana-admin:
      type: header
      name: Authorization
      value: ${ values.grafana.token }
```

- `name` is literal text. A header name has only the token characters of
  HTTP, and cannot be a header that frames or routes a request, for example
  `Host`, `Content-Length` or `Proxy-Authorization`. A query parameter name
  has only `A-Z`, `a-z`, `0-9`, `.`, `_`, `~` and `-`.
- Each other field is exactly one reference into `values`, for example
  `${ values.grafana.token }`. Literal text answers 400.
- `value`, `password` and `key` must read a secret source: a `$secret`
  value, the output of a provider or a rotator
  (`${ providers.<name>.<output> }`) that the document declares, a value of
  a profile that `imports` lists (`${ imports["<profile>"].values.<path> }`
  or `${ profiles["<profile>"].values.<path> }`), or a path that the
  document does not hold. A provider or rotator block must be in the
  document itself. A path that the document does not hold passes only when
  the document has imports, because only an import can give it. A field can read such a
  source through other values, but each value on the way must be exactly
  one reference, for example `${ values.token }`. A plain value, a literal,
  text around a reference, an operator, a function and a read of `$env`
  answer 400. So to send `Bearer <token>`, store the whole text as the
  `$secret`.
- A field cannot read a map or a list.
- The text of a `header` field or of a `basic` field cannot hold a control
  character, for example CR or LF. A `basic` user cannot hold `:`.
- A path that the document does not hold answers 400 when the document has
  no imports.
- The save cannot see a value that another profile gives, so it does not
  check that such a value is a secret. A check when the profile opens does
  not exist yet.

A change of a value that an export reads, directly or through other
expressions, is a routing change (see "Routing changes").

### Files

`files` is a map from a file name to an entry. The launcher writes each entry
as a file for the tool steps (see [Credential files for tool
steps](../guides/launcher-credentials.md)).

```yaml
exports:
  files:
    gcp-key.json:
      variable: GOOGLE_APPLICATION_CREDENTIALS
      content: ${ values.gcp.key }
```

- A file name has 1 to 63 characters of `a-z`, `0-9`, `.`, `_` and `-`, starts
  with a letter or a digit, and has no `..`.
- `files` holds at most 64 entries.
- An entry has exactly the keys `variable` and `content`. Any other key
  answers 400.
- `variable` is one of the names in the guide. Two entries cannot name the
  same variable.
- `content` is exactly one reference, with the rules of a secret field of
  `proxy`. Literal text answers 400.

## Secrets

The server seals each secret with a data key of the profile before it
writes anything. The plain text is in no table, no file, no log and no
audit entry.

- A read answers a secret as `"secret": true` with no `value`. The document
  of a revision holds `$sealed` values. A `$sealed` value works only in the
  profile that made it. A save with a `$sealed` value of another profile
  answers 400.
- A read of a revision with `showSecrets=true` also answers the plain text of each secret.
  It needs `profile:open` and a console session with a recent sign-in. An
  access token answers 403 with the error code `mfa.fresh-step-required`.
  A session with an old sign-in answers 401 with the same error code and the
  field `reauthenticate`. Each refusal writes an audit entry of the kind
  `reveal` with the outcome `failure`. The answer has `Cache-Control: no-store`. The
  server writes an audit entry of the kind `reveal` before it answers, and
  the entry names the number of values and never a value. If the server
  cannot write the entry, no value leaves. A read with `showSecrets=true`
  that lacks `profile:open` answers 403, and the server writes an audit
  entry of the kind `reveal` with the outcome `denied`.

## Open a profile

An open merges the profile with its imports, computes the `${ }` values and
seals the result with a data key of the profile. The answer holds the session
ID and its end, never a value. The session ID starts with `pos-`. `SERVER` is
the public URL of the server, and `TOKEN` is a personal token of a person:

```sh
SERVER=https://dustpan.example
TOKEN='<personal-token>'

printf 'Authorization: token %s\n' "$TOKEN" | curl -s -X POST -H @- -H "Content-Type: application/json" \
  -d '{"consumer":"api"}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/profiles/web/open"
```

The body has three fields:

| Field | Meaning |
| --- | --- |
| `paths` | The joined paths to read, for example `["region", "db.password"]`. Empty means all paths. At most 1,024 paths. A path has 1 to 1,024 bytes and no control character. |
| `consumer` | `api`, `console` or `pulumi`. Required. |
| `duration` | The life of the session, for example `"90m"`. Empty means 2 hours. From 1 minute to 12 hours. |

A later import wins over an earlier one: a map merges key by key, a list or
a scalar replaces, and a `null` deletes. A `null` for a part of a map that an
expression computed answers 400: set `null` for the whole map. A value that is
`$final` in an import cannot change: the open answers 422. An expression reads
`values` only: any other name answers 422. A profile with a provider block
answers 422, because no provider runs yet.

An import with `@<tag>` or `@<number>`, or with `at` in a map, reads that
revision. An import with no revision reads the newest one. A revision that
does not exist answers 404, and a retracted one answers 400. An import with
`merge: false` is not supported yet: the save answers 400, and so does the open
of a revision that an earlier build stored.

A session never holds a value with `$neverStore: true`, or a value that an expression
computes from one. An open that asks such a path answers 422 with the code
`profile.never-store`, and the message names the paths. An open with no `paths` asks
all paths, so it answers 422 too: list the paths that you want in `paths`.

This also applies to a path when a never-store value decides if the path has a value.
For example, an expression reads a never-store value and can give null, and an import
has another value at the same path. The answer is then 422 for each result of the
expression. A profile that puts a plain value at the path of the expression does not
get this answer.

An open can stop with another code for one of the results, for example
`profile.final` when the result replaces a final value. Such an answer can show
something about the never-store value to a person with `profile:open`.

A value that an expression computes from a secret is a secret too. The server
finds the reads in the syntax of the expression. An index that is not a string
literal, for example `values.db[values.key]`, counts as a read of all of
`values.db`.

An open needs `profile:open` only, with no fresh sign-in. A personal token
opens with no recent sign-in. A job token answers 403. This differs from the
reveal, which needs a console session with a recent sign-in. An open writes
one audit entry of the kind `access` with the consumer, the paths and the
profiles that it read, and never a value. A denial writes one entry with the
outcome `denied`.

An open reads at most 64 revisions, follows imports at most 16 levels deep,
and answers at most 4 MiB. The values that its expressions compute have the
same limit of 4 MiB in total. Each computed value also counts 24 bytes of
overhead, so many small values reach the limit earlier. The profiles that one
open reads store at most 500,000 paths together. Each profile also stores the
paths of its imports, so one path can count more than once. The paths of the own
values of these profiles have at most 32 MiB in total. An open takes at most 60 seconds. After that, it
answers 422 with the code `profile.limit`. The server sets no limit on the number of live
sessions of an owner.

## Read an open session

Only the principal that opened the session reads it. The answer maps each
path to its value and its secret mark. A read writes no audit entry. `SESSION`
is the session ID of the open:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/profile-sessions/$SESSION"
```

`?path=region` reads one path. An unknown path answers 404. The answer has
`Cache-Control: no-store`, because it can hold secrets.

A read checks `profile:open` again on the profile and on each profile that the
open imported. After one of these grants ends, the read answers 403 and
deletes the session. A new grant does not bring the session back. The audit
entry of the delete has the reason `the server deletes the open session after
a denied read`. If the delete fails, the
reason is `the server could not delete the open session after a denied read`.
The session then stays until it expires, and each read of it checks the grants
again. If the session ended at the same time, the reason is `the open session
ended before the denied read could delete it`.

A read by another principal answers 404: it never shows that the session
exists. A session that ended answers 404. A forged ID answers 404. A caller without
`profile:open` on the namespace gets 403 in each of these cases.

## Routing changes

A change of a provider block, a rotator block, `imports`, `exports` or
`execution` changes where secrets go. So does a change of a value that a block or an
export reads, directly or through other expressions. The exports are
`variables`, `files`, `pulumi`, `opentofu` and `proxy`. So does another
order of such expressions, because an expression reads only the ones before it.
Such a save needs `profile:open` as well as `profile:write`. Without it, the answer is 403 with the error code
`profile.routing-change-needs-open` and the list of the blocks and paths. The
audit log gets an entry with the outcome `denied`.

A stored secret is bound to its entry. A `$sealed` text is a routing change when
the revision before does not hold the same text with the same `$id` and the same
`$access`. So these actions need `profile:open` too:

- A save that changes `$access`, or that has a `$sealed` text with no `$id`.
- The first change of a profile that has a secret and no IDs.
- A rollback or a tag move to another value of a secret.
- A new tag on a revision with a secret.
- A retract that moves a tag to another value, another ID or another access of a
  secret.

A new `$secret` needs only `profile:write` when no block and no export reads it.
A block that gets the `id` of another block is a routing change.

If you edit a document in Git, read the profile again after the save and keep the
`$id` lines. When the refusal names a `$sealed` value with no `$id`, do the same.

The server decides this from the text of the two documents. It reports too
much rather than too little: an index that the server cannot compute counts
as a read of the whole tree. An open computes the expressions from the first
to the last, so another order of the expressions that a block or an export
reads is a routing change too. Comments do not count. Quotes count only when
they change the type of a value, for example `1` and `'1'`. A create with a
provider block is a routing change.

## Tags

A tag names one revision of a profile. The tag `latest` always names the
newest revision. Nobody moves or deletes `latest`: a `PUT` or a `DELETE` of
it answers 400 with the error code `profile.invalid`.

A profile has at most 32 other tags. A tag name has 1 to 63 characters of
`a-z`, `0-9`, `.`, `_` and `-`, and starts with a letter, so a tag is never
read as a revision number.

`PUT /profiles/{profile}/tags/{tag}` creates the tag or moves it. The body
names the revision, and can hold a reason for the audit entry:

```json
{"revision": 3, "reason": "Promote revision 3 to stable."}
```

`DELETE /profiles/{profile}/tags/{tag}` deletes the tag. The query value
`reason` goes to the audit entry. A `PUT` that names the revision that the
tag names already changes nothing.

| Answer | When |
| --- | --- |
| 400 `profile.invalid` | A tag name that is not valid, `latest`, or a revision below 1 in the body |
| 403 `profile.routing-change-needs-open` | A move that is a routing change, and the caller lacks `profile:open` |
| 404 `profile.not-found` | A revision or a tag that does not exist |
| 409 `profile.conflict` | Another request changed the tag at the same time. Read the tag again |
| 422 `profile.limit` | A new tag when the profile has 32 tags besides `latest` |

A tag move compares the document of the revision that the tag names before
the move with the document of the revision after it, with the rule of
[Routing changes](#routing-changes). A new tag compares with an empty
document, as a create does. The refusal writes an audit entry with the
outcome `denied`.

Each change of a tag writes an audit entry with the revision before and
after, and sends the notification `profile.tag-changed`. The notification
names the namespace, the profile, the tag and the two revisions, and never a
value.

## Rollback

`POST /profiles/{profile}/rollback` saves the document of an earlier revision
as a new revision. It is a save: it needs `If-Match` with the newest revision,
`profile:write`, `profile:open` for a routing change against the newest
revision, and `profile:manage` for a change of a flag. The reads of the document
must still resolve. The body names the revision, and can hold a reason:

```json
{"revision": 2, "reason": "Back to the region of last week."}
```

The answer is 201 with the profile and the new revision, as for a save. The
audit entry holds the change `rollback to` with the revision.

A caller with no `profile:read` on the profile gets 403 `access.denied` for each
import or read of the document that the save checks refuse. The answer is the
same for each cause. So it does not show if a profile exists that the caller
cannot open.

For a block with `use: outputs/opendustpan`, a rollback needs
`unit:read-outputs` on each stack and workspace that the revision reads. This
includes a deleted one, because a restore can bring it back. The rollback
skips one that is purged. The new revision reads the same stacks and
workspaces as the old one, also when another one has the name now.

| Answer | When |
| --- | --- |
| 400 `profile.invalid` | A revision below 1, the newest revision, a revision that does not exist, a retracted revision, or a document that a save refuses. For such a document, fix it and save it as a new revision. The message names no part of it |
| 403 `profile.routing-change-needs-open` or `access.denied` | A routing change or a new read, and the caller lacks `profile:open`. The audit entry has the outcome `denied` |
| 400 `profile.invalid` | A block with `use: outputs/opendustpan` that has no stored stack or workspace. Save the text as a new revision |
| 403 `access.denied` | The caller lacks `unit:read-outputs` on a stack or a workspace of a block. The message starts with the place in the document, for a caller with `profile:read`. The audit entry has the outcome `denied` |
| 403 `profile.flag-change-needs-manage` | A change of a flag, and the caller lacks `profile:manage`. The audit entry has the outcome `denied` |
| 412 | `If-Match` does not name the newest revision |
| 428 | No `If-Match` |

## Retract

`POST /profiles/{profile}/revisions/{revision}/retract` marks a revision that
nobody opens, imports, tags, rolls back to or reveals. It needs
`profile:manage` and a reason. The tags of the revision move to the
replacement that the body names, or, with no replacement, to the newest earlier
revision that is not retracted:

```json
{"replacement": 3, "reason": "A secret went into a plain value."}
```

The newest revision is never retracted: roll back first, then retract. A read
of the text of a retracted revision still works, and the answer holds
`retracted` with the replacement, the reason, who retracted it and when. A
read with `showSecrets` refuses it. After a restore, `retracted` can hold no
`replacement`: the profile then has no other revision that is not retracted
([Check the retracted profile revisions after a restore](../guides/backup-restore-upgrade.md#check-the-retracted-profile-revisions-after-a-restore)).
`If-Match` is optional: with it, a
retract on a stale read answers 412.

| Answer | When |
| --- | --- |
| 400 `profile.invalid` | No reason, the newest revision, a retracted replacement, or no earlier revision when the body names no replacement |
| 403 `profile.routing-change-needs-open` | A tag moves and the move is a routing change, and the caller lacks `profile:open`. The audit entry has the outcome `denied` |
| 404 `profile.not-found` | A revision or a replacement that does not exist |
| 409 `profile.conflict` | The revision is retracted, or another request changed the profile at the same time |

The retract writes an audit entry with the revision, the replacement and each
tag that moved, and sends the notification `profile.revision-retracted`.

## Diff

`GET /profiles/{profile}/diff` compares two revisions of one profile, or of
two profiles of one namespace. The query values:

| Value | Meaning |
| --- | --- |
| `from` | Required. The revision to compare from: a number, `latest` or a tag |
| `to` | The revision to compare to: a number, `latest` or a tag. The default is `latest` |
| `toProfile` | Another profile of the namespace, by name or ID, for the side `to`. The default is the profile of the path |
| `showSecrets` | `true` also answers the value of each secret. It needs `profile:open` and a fresh sign-in, as a read with `showSecrets` |

```json
{
  "from": {"profile": "prf-k3v9q2m7x4t8p1w6z5r0", "name": "payments/aws-prod", "revision": 6},
  "to": {"profile": "prf-k3v9q2m7x4t8p1w6z5r0", "name": "payments/aws-prod", "revision": 8},
  "text": " schemaVersion: 1\n values:\n-  region: eu-west-1\n+  region: us-east-1\n",
  "secrets": [{"path": "db.password", "change": "unchanged"}]
}
```

`text` holds each line of both documents with ` `, `-` or `+` in front. It is
empty when the documents are equal. With more than 1000 changed lines, it
shows each old line with `-` and each new line with `+`. A secret shows as a
`$sealed` value in the text.

`secrets` holds each path of a static secret of either side, with `change`:
`added` or `removed` for a path on one side. For a path on both sides, the
answer depends on the caller:

- A caller with `profile:open` on both sides gets `unchanged` or `changed`.
  The server opens the sealed values in memory to compare them, so a value
  that a person set again to the same text is `unchanged`, also between two
  profiles.
- Each other caller gets `present`. The server opens no value. So a caller
  who may write a secret but not open it cannot save a guess and use the
  diff to learn if the guess is the value.

Without `showSecrets`, the answer holds no value. With it, each item also
holds `from` and `to`, the answer has `Cache-Control: no-store`, and each side
writes an audit entry of the kind `reveal`.

| Answer | When |
| --- | --- |
| 400 | No `from`, a `from` or `to` that is not a revision or a tag, or a `showSecrets` that is not `true` or `false` |
| 403 | The caller lacks `profile:read`, or `profile:open` with `showSecrets`. A reveal with an old sign-in answers `mfa.fresh-step-required` |
| 404 | A profile, a revision or a tag that does not exist |

The diff compares the text. It does not compare the hosts that the blocks
of the two revisions reach after the expressions run.

## Labels

A label is a key and a value on a profile, for views, filters and search. A
label grants nothing. A profile has 0 to 32 labels. A key has 1 to 128
characters, and a value has 0 to 256 characters, of letters, digits and `.`,
`_`, `:`, `/` and `-`, as a label of a unit. A label change needs
`profile:write` only, and makes no revision.

`PATCH /profiles/{profile}/labels` takes a JSON Merge Patch of the labels. A
key with a value sets the label. A key with `null` deletes it. The query value
`reason` goes to the audit entry:

```json
{"labels": {"team": "payments", "env": "prod", "old": null}}
```

The answer holds all the labels after the change:

```json
{"labels": {"env": "prod", "team": "payments"}}
```

`GET /profile-labels` answers each key of the live profiles of the namespace
with its values, in order:

```json
{"labels": [{"key": "env", "values": ["dev", "prod"]}]}
```

| Answer | When |
| --- | --- |
| 400 `profile.invalid` | A body with no `labels` object, or a key or a value that breaks the rule |
| 409 `profile.conflict` | Another request changed the labels at the same time. Read them again |
| 422 `profile.limit` | The change gives the profile more than 32 labels |

Each change writes an audit entry with each label before and after, and sends
the notification `profile.label-changed` with the keys that changed. A patch
that changes nothing writes no entry.

## Imports and reads of other profiles

A document reads another profile of the same namespace in two ways: an item
of `imports`, and `profiles["<name>"]` in an expression. Each name is a string
literal, with an optional `@<tag>` or `@<number>`. A save checks each read
from the text of the document:

- A computed name, for example `profiles[values.name]` or `profiles.shared`,
  answers 400 with the error code `profile.invalid`. The same rule applies to
  `imports["<name>"]`.
- A profile that does not exist answers 400. A tag that the profile does not
  have answers 400. A revision number that the profile does not have answers
  400. The message names the read. A read of a tag resolves to the revision
  that the tag names at the save.
- A read that the revision before did not have needs `profile:open` on the
  profile that it reads, as well as `profile:write`. Without it, the answer is
  403 with the error code `access.denied`. A save that keeps a read needs no
  new check for it.
- A read back to the saved profile, directly or through other profiles,
  answers 422 with the error code `profile.import-cycle`. The message names
  the cycle, for example `b -> a -> b`. A profile that imports itself is a
  cycle.
- A chain of reads of more than 16 levels below the saved profile answers 422
  with the error code `profile.limit`, and the message names the chain.
  The checks for a cycle and for the depth follow the newest revision of each
  profile that a named profile reads.
- A document names at most 64 revisions, and the saved one counts. Each
  revision counts once, also when the document names it with a number and with
  a tag. A save above the limit answers 422 with the error code
  `profile.limit`. A stored document above the limit stays readable, and its
  next save must name fewer. The revisions that the named profiles read do not
  count here. An open counts them.

Each of these refusals writes an audit entry with the outcome `failure`, or
`denied` for a missing `profile:open`. The entry names the profile and never a
value. [Refused writes of a profile](../guides/audit-log.md#refused-writes-of-a-profile)
says what each `reason` of an entry means. The refusal of a computed name writes no entry: it is an error in the text
of the document, as an unknown key is.
An open checks cycles and the depth again, because a later revision of an
imported profile can make a cycle.

## A refusal with no audit entry

Some refusals need the profile or its document, for example a cycle of imports, a
flag change without `profile:manage` or a delete of a profile in use. When the
server cannot write the audit entry of such a refusal, the answer is a fault, most
often 503 or 500, and does not name the refusal. The server log then holds a
warning with the action and the outcome.

A caller that lacks the action of the route itself still gets 403. For that
refusal, the server logs and counts a missing entry
([Audit log](../guides/audit-log.md#denial-entries)).

An open of a profile for a job follows the same rule: when the server cannot
write the entry of its refusal, the job gets the fault and no value.

## Attachments

An attachment names a profile and an object: a namespace, a collection or a
unit. A job of a covered unit fixes the revision of the profile when it starts.
See [the start of a job with a profile](jobs-api.md#start-a-job-of-a-workspace-with-a-profile).
Each tool step of the job opens the profile through the runner protocol.
The job proxy does not open profiles.

`POST /profile-attachments` attaches a profile:

```json
{
  "profile": "payments/aws-prod",
  "object": {"kind": "unit", "id": "ws-4f2k9"},
  "tag": "stable",
  "position": 1,
  "reason": "Deploys need the AWS account"
}
```

| Field | Meaning |
| --- | --- |
| `profile` | The name or the ID of the profile |
| `object.kind` | `namespace`, `collection` or `unit` |
| `object.id` | The stable ID of the unit or the collection. Leave it out for `namespace` |
| `tag` | The tag that names the revision. The default is `latest` |
| `position` | The place of the profile on the object, from 1 to 100. A higher position merges later and wins |
| `reason` | Optional. The audit record holds it |

Find the ID of a unit with `GET /units` and the ID of a collection with
`GET /collections`. An object holds at most 20 attachments, each profile one
time and each position one time.

The answer has these fields:

| Field | Meaning |
| --- | --- |
| `id` | The ID of the attachment. It starts with `pat-` |
| `profile` | The ID of the profile |
| `object` | The `kind`, the `id` and the `name` of the object. The name is the reference of the object now. A caller with `profile:read` sees it, also without `unit:read` |
| `tag`, `position` | As in the request |
| `authority` | The ID of the principal whose grants the attachment uses |
| `createdBy`, `createdAt` | Who attached the profile, and when |
| `etag` | The value for `If-Match`. The `ETag` header has the same value |

### The attachment authority

The caller of the attach becomes the attachment authority. The caller needs:

- `profile:attach` on the profile
- `profile:open` on the profile, and on each profile that the tagged revision
  imports or reads
- `unit:manage` on the object

A refusal answers 403, stores nothing and writes an audit record. A credential
with no principal, for example a bootstrap administrator token, cannot be an
authority: 403 `profile.attachment-authority`. Attach the profile as a user or a
service account. A job token never has `profile:attach`: 403 `access.denied`.

`POST /profile-attachments/{attachment}/reauthorize` makes the caller the
authority. Use it when the authority leaves the team or loses an action. The
caller needs each action of an attach. The query parameter `reason` goes into
the audit record.

### Change and delete an attachment

An attachment does not change, except its authority. To change the tag or the
position, delete the attachment and attach the profile again. A delete and a
`reauthorize` need `If-Match` with the `ETag` of the attachment: 428 without it,
and 412 when another request changed the attachment.

A repeat of a delete with the same `Idempotency-Key` needs `profile:attach` and
`unit:manage` on the namespace, because the attachment does not exist.

A rename of the unit, the collection or the profile keeps the attachment. A
unit that moves to another collection gets the attachments of that collection
and loses those of the collection before. The purge of a unit and the delete of
a collection delete their attachments.

A delete of an attached profile answers 409 `profile.in-use`. The message has the
number of attachments and names at most 10 objects that you may read.

A delete of a profile that a job reads answers 409 `profile.in-use` until the job
ends. This includes a profile that an attached profile imports. The message has the
number of jobs and names at most 10 jobs that you may read. Wait for each job, or
cancel it. A job that the server cannot read counts too: cancel it.
If the server needs to check more than 1000 jobs or read more than 64 MiB of
job data, it refuses the delete and says that the count is incomplete.

A restore of a damaged backup can leave an attachment that the server cannot
read. A list that holds it answers 400 and names its ID and its version, and no
part of the list is left out in silence. Delete that attachment with `If-Match:
"<ID>.<version>"`. This delete needs `profile:attach` and `unit:manage` on the
namespace.

### The list

`GET /profile-attachments` answers `attachments`, in the order of the IDs, and
`nextPageToken` when there can be more. A last page can be empty. The query
parameters:

| Parameter | Meaning |
| --- | --- |
| `profile` | Only the attachments of this profile, by name or ID |
| `unit` | Only the attachments that the unit with this ID holds itself. The list leaves out those of its collection and its namespace |
| `pageSize` | 1 to 100. The default is 50 |
| `pageToken` | The `nextPageToken` of the page before, with the same filters |

### Errors of the attachments

| Answer | Cause and next step |
| --- | --- |
| 400 `profile.invalid` | A field is not valid, or the tagged revision reads a retracted revision |
| 403 `access.denied` | An action is missing. The message names the action. This answer can show that the profile or the object exists |
| 403 `profile.attachment-authority` | The credential cannot be an authority. Use a user or a service account |
| 404 `profile.not-found` | No such profile, tag or attachment. List them with `GET /profiles` |
| 404 `profile.object-not-found` | No such unit or collection in the namespace |
| 409 `profile.conflict` | The object holds the profile or the position already |
| 422 `profile.limit` | The object holds 20 attachments. Or the profile reads more than 64 revisions, more than 16 levels of imports, or more than 256 named revisions and tags |
| 422 `profile.reference` | An import names a profile that is gone, or that was made again after the save. Save a new revision |

## Concurrency

Each answer that returns one profile has an `ETag` header and an `etag`
field. The read of a revision has the header too, with
the tag of the newest revision. So to save an edit, start from the document of
`latest`, not from an earlier revision. The tag names the newest revision: `"prf-k3v9q2m7x4t8p1w6z5r0.3"`. A write on
`/revisions` needs `If-Match` with the tag that the caller read. A missing
header answers 428. A tag that is not the newest revision answers 412. A
weak tag (`W/"..."`) answers 412, because the server compares tags in the
strong way. `DELETE /profiles/{profile}` takes `If-Match` too, but
does not need it.

## Lists

A list takes `pageSize` (1 to 500, 100 by default) and `pageToken`. The
answer holds `nextPageToken` when more items follow. A token works only for
the query that made it. `GET /profiles` also takes `folder`. The list of
revisions and the list of deleted profiles take the same two values.

## The key for a safe retry

Each write takes the header `Idempotency-Key`. The write routes are the
create (`POST /profiles`), the save (`POST /profiles/{profile}/revisions`),
the delete (`DELETE /profiles/{profile}`), the restore
(`POST /profiles/{profile}/restore`), the change of the settings
(`PATCH /profiles/{profile}/settings`), the tag writes
(`PUT` and `DELETE /profiles/{profile}/tags/{tag}`), the label change
(`PATCH /profiles/{profile}/labels`), the rollback, the retract and the open
(`POST /profiles/{profile}/open`). The header is optional. A client
that retries a call that timed out sends the same key again, and the server
does the write one time.

- **The key.** A string of 1 to 255 printable ASCII characters. Use a random
  value, for example a UUID. A key that is not valid answers 400 with the
  error code `request.idempotency-key-invalid` and changes nothing.
- **The scope.** The server keeps the first answer for the caller, the method,
  the path and the key. The same key from another caller, or on another path,
  is a new key. A caller never sees the answer of another caller.
- **A replay.** A request with a known key and the same body, query,
  `If-Match` header and `If-None-Match` header gets the first answer again, with its status and its headers, and the server
  does not write again. The answer has the header `Idempotent-Replayed: true`.
  The server checks the permissions of the caller again before it sends the
  answer. A caller that lost the permission gets 403.
- **Another request.** The server compares the body, the query, `If-Match` and
  `If-None-Match`. The same key with another one of them answers 422 with
  the error code `request.idempotency-key-reused` and changes nothing.
- **Another profile with the name.** A path can name the profile by its name.
  When you delete the profile and make a new one with the same name, a key that
  a request on the old profile used answers 422 with the error code
  `request.idempotency-key-reused` and changes nothing. While no profile has the
  name, the key gets the first answer.
- **A request that runs.** A request with a key whose first request has not
  ended answers 409 with the error code `request.idempotency-key-in-progress`.
  Try again later. A first request that has no answer after 5 minutes (for
  example after a crash) expires. The next request with the key then does the
  write.
- **Which answers the server keeps.** The server keeps the answer of a write
  that succeeded. It does not keep an error answer, so a retry with the same
  key after the client fixes the cause does the write. The server never keeps
  400, 401, 403, 404, 409, 412, 422, 423, 429 or 5xx.
- **The open keeps the session ID only.** The answer of an open can hold
  secrets, so the server never keeps it. A replay of the key answers 409 with
  the error code `request.idempotency-key-replayed-secret` and the session ID
  in `objectID`. Read the session, or send a new key to open again.
- **For how long.** 24 hours from the first request. A restore of a backup
  deletes all keys. A change of the key-encryption key, or the loss of it,
  deletes all keys too: the server cannot open the key of its hashes, so it
  makes a new one.
- **What the server keeps.** The first answer, and a keyed hash of the request
  body. The server never keeps the body. The answer of a write holds no secret
  value.

A server that has no store of keys answers 400 with the error code
`request.idempotency-key-unsupported` to a write with the header. The server
never ignores a key without an error.

## Errors

An error has the fields `code` (the HTTP status), `message` and, for most
errors, `errorCode`.

| Status | When |
| --- | --- |
| 400 | A bad name, document, body or query value. A read of a profile, a tag or a revision that does not exist, or a computed name in `profiles[...]` |
| 401 | No valid token |
| 403 | The caller lacks the action (`access.denied`). A save or a rollback of a block with `use: outputs/opendustpan` needs `unit:read-outputs` on each stack and workspace that the block reads. The IP allowlist refuses the address (`access.ip-not-allowed`). A session check fails (`session.csrf`, `session.other-site`). A routing change lacks `profile:open` (`profile.routing-change-needs-open`). A change of a flag lacks `profile:manage` (`profile.flag-change-needs-manage`). A console session has an old sign-in (`mfa.fresh-step-required`) |
| 404 | An unknown namespace, profile, revision, tag or session |
| 404 | A save of a block with `use: outputs/opendustpan` that names a stack or a workspace that does not exist, or that the caller cannot see (`profile.object-not-found`) |
| 409 | A name in use, or a tag or labels that another request changed at the same time (`profile.conflict`) |
| 409 | A request with a key whose first request has not ended, or a replay of an open key (`request.idempotency-key-replayed-secret`) |
| 409 | A delete of a profile that a live profile, an attachment or a job uses (`profile.in-use`), or of a profile with deletion protection (`profile.deletion-protected`) |
| 409 | A restore onto a name that a live profile holds, or of a profile that reads a deleted profile (`profile.conflict`) |
| 415 | A change of the settings that is not `application/merge-patch+json` or `application/json` |
| 412 | `If-Match` does not match the newest revision |
| 422 | A document above a limit, a `schemaVersion` above 1, or a key that a request with another body used |
| 422 | A save whose chain of imports is deeper than 16 levels, or whose document names more than 64 revisions (`profile.limit`) |
| 422 | A save whose imports or `profiles[...]` reads make a cycle (`profile.import-cycle`) |
| 422 | An open that a provider block stops (`profile.provider`), a never-store path (`profile.never-store`), or a changed final value (`profile.final`) |
| 422 | An open that reads outside `values` (`profile.reference`), an import cycle (`profile.import-cycle`), or an open above a limit, for example the limit of 60 seconds (`profile.limit`) |
| 422 | An open with an expression that is too large, or that needs more work than one run allows (`profile.limit`). The work counts the bytes and the items that the expression reads, and each turn of a loop. The message names the path of the expression |
| 428 | A write with no `If-Match` |
| 503 | An open with an expression that reached its time limit of 50 ms, or that found no free run (`profile.unfinished`). The server can be slow, or the expression can need too much work. The message names the path of the expression. Send the request again. If the answer stays the same, make the expression simpler |

## Backups and deletes

The profiles, their revisions, their tags, their labels, their retractions,
their reads of other profiles and their settings are part of each backup, also the deleted profiles in their
recovery window. A restore of a backup brings back each deleted profile with
its delete time and the end of its window.

### Delete a profile

`DELETE /profiles/{profile}` is a soft delete. The name is free at once, and
an open or a read of the profile answers 404. The revisions and the data key
of the secrets stay until the end of the **recovery window**: the time of the
delete plus the soft-delete retention of the server (`--soft-delete-retention`,
`720h` by default). The audit entry of the delete holds the end of the window
as `purgeAfter`.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -X DELETE -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/profiles/payments%2Faws-prod"
```

A delete fails, changes nothing, and writes an audit entry with the outcome
`failure`, when:

- the newest revision of a live profile imports the profile or reads it with
  `profiles[...]`: 409 `profile.in-use`. The message names each such profile
  and its revision. Save each one without the read, then delete again.
- the deletion protection of the profile is on: 409
  `profile.deletion-protected`. Turn it off with the settings route below,
  then delete again.

The server sends the notification `profile.deleted` to the administrators of
the namespace, with the end of the window.

### List the deleted profiles

`GET /deleted-profiles` answers the deleted profiles of the namespace,
ordered by name, then by ID. Two deleted profiles can have the same name.

```json
{
  "profiles": [
    {
      "id": "prf-k3v9q2m7x4t8p1w6z5r0",
      "namespace": "acme",
      "name": "payments/aws-prod",
      "folder": "payments",
      "revision": 3,
      "deletedAt": "2026-12-18T10:00:00Z",
      "purgeAfter": "2027-01-17T10:00:00Z"
    }
  ]
}
```

### Restore a deleted profile

`POST /profiles/{prf-ID}/restore` brings the profile back in its recovery
window, with its ID, its name, its revisions, its settings and its data key.
The path names the profile by its ID, because a live profile can hold the
name. The query value `reason` goes to the audit entry.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -X POST -H @- \
  "$SERVER/api/dustpan/v1/namespaces/acme/profiles/prf-k3v9q2m7x4t8p1w6z5r0/restore"
```

A profile whose newest revision has an [execution block](#execution) comes back
only for a person who also has `profile:open` on the namespace. A grant on the
profile or on its folder does not count while the profile is deleted. If you do not have it, the answer
is 403 `profile.routing-change-needs-open`, and the audit log gets an entry with
the outcome `denied`.

The answer is 200 with the profile and its `ETag`. Each of these refusals
writes an audit entry with the outcome `failure`:

| Status | When |
| --- | --- |
| 400 `profile.invalid` | The path holds a name. Read the ID with `GET /deleted-profiles` |
| 400 `profile.invalid` | The server cannot read the document of the newest revision. The message names the revision |
| 404 `profile.not-found` | No deleted profile has the ID, or its window ended, or the purge deleted it |
| 409 `profile.conflict` | A live profile holds the name. The message names that profile. Delete it first |
| 409 `profile.conflict` | The newest revision reads a profile that is not live. The message names it. Restore it first |
| 422 `profile.limit` | The namespace holds 1,000 live profiles |

The server sends the notification `profile.restored`.

### The purge

The schedule `profile.retention-expiry` runs each hour. It purges each deleted
profile whose window ended: in one transaction it deletes the revisions, the
labels, the tags, the retractions, the reads that name the profile, the open
sessions, the data key and the profile. The audit entries stay. One run purges
at most 100 profiles. The purge runs as the housekeeping principal
`housekeeping:profile-purge`, which holds `profile:purge` on each namespace
through a stored grant. Each purge writes an audit entry with the action
`profile:purge`. When the grant of a namespace is revoked, the purge keeps the
profiles of that namespace, writes one entry with the outcome `denied` for
that namespace in each run, and goes on with the profiles of the other
namespaces.

### Deletion protection

`GET /profiles/{profile}/settings` answers the settings and the `ETag` of the
profile. `PATCH` changes them with a JSON Merge Patch. It takes `If-Match`
(412 on a stale tag) and the query value `reason`.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -d '{"deletionProtection": true}' \
  "$SERVER/api/dustpan/v1/namespaces/acme/profiles/payments%2Faws-prod/settings"
```

```json
{"deletionProtection": true}
```

A new profile has deletion protection off. The audit entry of a change holds
the old and the new value.

Open sessions are part of no backup. A restore empties the table. The server
deletes each ended session on a schedule.
