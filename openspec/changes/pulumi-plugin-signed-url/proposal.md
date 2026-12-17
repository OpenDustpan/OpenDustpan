---
version: 1
---

Issue: #4110. RFC: `docs/rfc/0137-install-of-a-private-pulumi-plugin-with-the-cli.md` (option 3, owner decision of 2026-12-16).

## Why

**Persona: developer.** A developer uses the Pulumi CLI against OpenDustpan. The
developer installs a private resource plugin of the namespace `acme` with
`pulumi plugin install resource acme/payments 1.0.0`, and the command works. No
credential is in a URL, in shell history or in a CI log line that the developer
writes. Today the command gets 401, because the CLI sends no credential to a
plugin server (RFC 137, "Problem").

**Persona: agent.** A CI job or a program installs the plugin with no person at
the keyboard, with the same command or with a fallback that a script can run.

The user path this change must make work:

1. **CLI login.** `pulumi login https://dustpan.example.com` with an access
   token that holds `registry:read` in `acme`. This works on main.
2. **CLI install.** `pulumi plugin install resource acme/payments 1.0.0`. The
   CLI asks the backend registry route
   `GET /api/registry/packages/private/acme/payments/versions/1.0.0` with the
   access token. The answer holds a `pluginDownloadURL` with a short-lived
   signature in a path segment. The CLI appends the archive name and downloads
   with no credential.
3. **Fallback A (curl).** Download the archive with `curl` and the token from
   the existing plugin route, check the SHA-256, and run
   `pulumi plugin install resource payments 1.0.0 --file <archive>`.
4. **Fallback B (our CLI).** `opendustpan registry plugin install acme/payments 1.0.0`
   does the download of fallback A, checks the SHA-256 and runs the Pulumi CLI
   with `--file`.
5. **Docs page.** `docs/registry/pulumi-plugins.md` shows the three ways. Each
   command on the page runs as written in the e2e suite.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The CLI is not logged in to OpenDustpan, or to another backend. | The CLI asks the public registry and says "package acme/payments@1.0.0 not found". | `pulumi login https://dustpan.example.com` |
| The token has no `registry:read` in `acme`, or the namespace, plugin or version does not exist. | 404 with code `registry.not-found`: "plugin acme/payments version 1.0.0 not found". The answer is the same for each cause, so it tells nothing about what exists. | `opendustpan registry release list --namespace acme` |
| The version is revoked. | Discovery: 404 with the same text. Download with a URL issued before the revoke: 409 with code `registry.version-revoked`. | `opendustpan registry release list --namespace acme` |
| The signed URL expired (more than 360 seconds old), was altered, or names a session key version that the server retired. | 403 with code `registry.signature-invalid`. The Pulumi CLI prints "403 HTTP error fetching plugin from ...". | `pulumi plugin install resource acme/payments 1.0.0` (asks for a new URL) |
| The server sends the largest number of plugin downloads now. | 503 with code `registry.spools-busy` and `Retry-After`. | `pulumi plugin install resource acme/payments 1.0.0` after the `Retry-After` time |
| The bare name of the plugin is in the list of names that the Pulumi CLI resolves without a registry (for example `random`). | The CLI installs the public plugin of that name and asks no registry. | `pulumi plugin install resource acme/random 1.0.0` (the `<namespace>/<name>` form) |

Evidence for the claims above (Pulumi CLI source at `pulumi/pulumi@61cf895`, and
the real CLI 3.268.0 from the pinned list of (read only) `e2e/tool.go`, run on 2026-12-16
against a local listener that logs each request):

- `--server` skips the registry lookup. Source:
  pkg/cmd/pulumi/packageresolution/package_resolution.go (in pulumi/pulumi) `Resolve`: "if
  registry.IsPreRegistryPackage(spec.Source) || spec.PluginDownloadURL != "" ...
  return remoteResolution()". Real CLI: with `--server`, the listener logged one
  request, the archive, and no `/api/registry` request.
- The two-part and three-part names ask
  `GET /api/registry/packages/private/acme/payments/versions/1.0.0` with
  `Authorization: token ...`. The bare name asks
  `GET /api/registry/packages?limit=499&name=payments` first. Real CLI log:

  ```text
  GET /api/registry/packages/private/acme/payments/versions/1.0.0 auth=present:token
  GET /api/dustpan/v1/plugin-downloads/SIGSEGMENT/pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz auth=none
  GET /api/registry/packages?limit=499&name=payments auth=present:token
  ```

- The https source appends `/pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`
  and sends no `Authorization` header. A signature in a query string breaks the
  path. Real CLI log for `--server 'http://127.0.0.1:8765/dl?sig=QSIG'`:
  `GET /dl?sig=QSIG/pulumi-resource-payments-v1.0.1-linux-amd64.tar.gz auth=none`.
- The CLI redacts user info and query keys such as `sig` (sdk/go/common/util/httputil/redact.go (in pulumi/pulumi)
  `RedactURL`). It does not redact a path segment. The real CLI printed the full
  path with the signature segment in its error text at the default verbosity.
- A bare name in the CLI's built-in list skips the registry. Real CLI:
  `pulumi plugin install resource random 4.0.0` sent no request to the backend
  and installed the public plugin.
- `PULUMI_DISABLE_REGISTRY_RESOLVE=true` turns the lookup off. Real CLI: "Unable
  to resolve package from name: package acme/payments@1.0.0 not found", and no
  request.
- `--file` skips the lookup: `plugin_install.go` resolves a resource plugin only
  `if cmd.file == ""`. With `--file`, the CLI checks no checksum
  (`getFilePayload` reads the file only).
- `pulumi up` does not use the registry lookup to install a missing plugin.
  pkg/engine/plugins.go (in pulumi/pulumi) `ensurePluginsAreInstalled` and `installPlugin` use the
  `PluginDescriptor` of the program, whose download URL comes from the
  `pulumi-plugin.json` of the provider SDK. They call no registry. The plugin
  host gets a package resolver with the backend registry
  (pkg/backend/host.go (in pulumi/pulumi) `DefaultHostFactory`), which a language host may call
  for the `packages` of `Pulumi.yaml`. That path was not run with the real CLI.
- The Pulumi-compatible API on main has no registry route:
  `rg -n 'api/registry' internal/api/pulumi` gives no output.
- No route on main serves `plugin-downloads`:
  `rg -n 'plugin-downloads' -g '!openspec/**' .` gives no output.

## What Changes

- **Discovery (Pulumi-compatible API).** Two NEW routes in
  `internal/api/pulumi`: `GET /api/registry/packages/{source}/{publisher}/{name}/versions/{version}`
  and `GET /api/registry/packages?name=...`. `source` is `private`,
  `publisher` is the namespace name, `name` is the plugin name. Each answer
  that names a version holds a signed `pluginDownloadURL`.
- **Signed plugin URL.** A NEW signer in `pkg/registry`. Its key is a
  purpose key, HKDF from the version of the session key ring that seals now
  (owner decision of 2026-12-16). No key, key table or rotation route of its
  own. Scope: namespace ID, plugin,
  version, any platform. Validity: 300 seconds plus 60 seconds of clock skew.
  The effective value is in the discovery answer and in the settings API
  (`GET /api/dustpan/v1/settings`).
- **Download route (tool-neutral API).** NEW
  `GET /api/dustpan/v1/plugin-downloads/{token}/{file}`. It needs no
  `Authorization` header. It checks the signature and the expiry, checks again
  that the issuer may read the namespace, checks that the version is not
  revoked, checks the SHA-256 before the first byte, and audits each download
  with the grant that issued the URL.
- **Life cycle in discovery.** `latest` and the list skip retracted and revoked
  versions. An exact retracted version still resolves, so a pinned install
  works. A revoked version never resolves, and a URL issued before the revoke
  stops working.
- **Fallback B.** NEW command `opendustpan registry plugin install <namespace>/<name> <version>`.
- **Docs and e2e.** `docs/registry/pulumi-plugins.md` gets the three ways, and
  the e2e suite runs each command of the page with the real Pulumi CLI.

Out of scope:

- The basic scheme in the shared route guard (owner decision 2 of
  2026-12-16). `route.Guard.Authenticate` does not change.
- A scoped read-only token kind (RFC 137 option 2).
- `pulumi up` auto-install from a server URL in an SDK. The docs say to run
  `pulumi plugin install` first. The engine then finds the plugin and
  downloads nothing.
- `pulumi package publish` and the other write routes of the Pulumi registry.
- The provider file URLs of the OpenTofu registry protocol
  (`signed-file-urls-registry-need`).

Depends on:

- ADR 420 (pull request #5100): the rule that allows the purpose key.
- the branch work/dec16-session-key-ring: the session key ring of ADR 297 and its NEW
  port `session.PurposeKeys`. On main the ring has its ports only
  ((read only) `pkg/session/cookie.go`), and its conformance suite skips every case. This
  change cannot sign a URL until that change lands.

- `artifact-registry-lifecycle-cli`: the version states and the
  `opendustpan registry` command group. Until it lands, every stored version is
  `published` and the life-cycle scenarios stay open.

## Usability

Where the path still costs the person time or surprises them:

- The bare form `pulumi plugin install resource payments 1.0.0` works only when
  one namespace that the caller can read has a plugin `payments`, and the name
  is not in the CLI's built-in list. The docs use the `<namespace>/<name>` form
  everywhere.
- The Pulumi CLI prints the signed URL in its error text and at `-v=1`. The URL
  stays valid for at most 360 seconds and for one plugin version only. The docs
  say so.
- A fresh CI runner must run `pulumi plugin install` before `pulumi up`.
- The Pulumi CLI does not show the body of a 403 or a 409. The person sees only
  the status. The docs page lists each status and its cause.

## ADR check

Each quote is copied from the file in `docs/adr/`. The "Current rule" comes from
`docs/adr/INDEX.md`.

**ADR 257: Providers and modules: the tools' own registry protocols first, and no OCI endpoint now.** Not owner-tagged (decided by the product manager under the owner's delegation).

- Changed by: none. Current rule: this ADR.
- Quote: "When OpenDustpan serves providers and modules, it serves them through the HTTP protocols of the tools: ... and the plugin download URL for the Pulumi CLI."
- Effect: the change serves the plugin download URL and the backend registry route that the Pulumi CLI already calls. No OCI endpoint.
- Conflict: none.

**ADR 250: Defense in depth for security code.** Owner-tagged ("The project owner decided it").

- Changed by: ADR 382 extends decision 3; ADR 396 extends decision 5. Current rule: this ADR, with ADR 382, 396.
- Quote: "Every security-relevant path has at least two independent layers. Each layer must stop the attack alone, without help from the others."
- Quote (ADR 382): "a repeated domain refusal writes its audit entry through the shared denial limiter, with the count of the refusals" (from the "Changed by" line of ADR 250).
- Quote (ADR 396): "a refusal that the CLI makes before it sends a request has no audit entry. The server audits each call that reaches it." (from the "Changed by" line of ADR 250).
- Effect: the design has one table of layers for each of the discovery handler, the service, the signer and the download handler, with a hostile test for each layer. The refusals go through the denial limiter. `opendustpan registry plugin install` writes no audit entry for its own usage errors.
- Conflict: none.

**ADR 345: An artifact version has four states.** Owner-tagged ("Four states (owner, 2026-11-07)").

- Changes ADR 269 decision 11. Current rule: this ADR.
- Quote: "The state of an artifact version is `published`, `deprecated`, `retracted` or `revoked`."
- Quote (ADR 269 decision 11, which ADR 345 changes): "A "yank" takes a version out of the index and keeps it downloadable, so a lock file still works. A "revoke" blocks the version."
- Effect: `latest` and the list skip `retracted` and `revoked`. An exact `retracted` version resolves. A `revoked` version never resolves or downloads. A `deprecated` version resolves as `published` (see Open questions, considered question 6).
- Conflict: none. The words of the owner decision do not change.

**ADR 217: Customer-managed keys for each namespace: the key hierarchy and rotation (owner).** Owner-tagged (title).

- Changed by: ADR 220 changes decision 18. Current rule: this ADR, with ADR 220.
- Quote (decision on the key hierarchy): "A namespace key version is a random 256-bit key. The server never derives one key from another key."
- Effect: the URL key is a purpose key, HKDF from a session key version.
- Conflict: none after ADR 420, which changes decision 1: "The server never derives one key from another key" now applies to key versions. A purpose key under ADR 420 can come from a key version.

**ADR 297: Console sessions are sealed cookies, not stored sessions.** Owner set the direction; the PM details are accepted by the owner with the merge.

- Changed by: ADR 301 extends decision 1; ADR 333 extends decision 4. Current rule: this ADR, with ADR 301, 333.
- Quote (decision 10): "A session key version is a random 256-bit key, with an ID with the prefix `sk-`. The key-encryption key wraps each version (ADR 217), and SQL keeps the wrapped version (`session.KeyStore`). So each replica opens each cookie. No key comes from another key, as ADR 217 says. Only the sealer opens a version, and its keys never leave the memory of the process."
- Effect: the URL key comes from the ring through the NEW port `session.PurposeKeys`. The raw version bytes stay in the ring. Only a derived key, as an HMAC, leaves it. A new version does not end issued URLs; a retirement does, within the reload interval of decision 11.
- Conflict: none after ADR 420, which changes decision 10: the session key ring can give a purpose key of a session key version, and the raw bytes of a version still never leave the ring.

**ADR 420: Purpose keys: a key for one purpose can come from a key version.** Owner-tagged (each decision carries "(owner)"). Accepted 2026-12-16, in pull request #5100 (not on main yet).

- Changes ADR 217 decision 1 and ADR 297 decision 10; extends ADR 151 decision 1. Changed by: none. Current rule: this ADR.
- Quote (decision 4, catalog row): "`opendustpan plugin-download-url v1` | the session key version that seals now (verify: any version that is not retired) | none | HMAC-SHA-256 of a signed plugin download URL".
- Quote (decision 5): "A value of a purpose of the ring is valid for a shorter time than the time between the last seal of a version and its retirement. So a normal rotation never ends a valid value early."
- Quote (decision 3.6): "A token of a purpose has a prefix that differs from the prefix of each other token of the same parent."
- Effect: the design follows each limit of decision 3: one parent, HKDF-SHA-256, the fixed label, no salt, never stored, derived in the ring code, the key ID and the purpose label in the MAC input, the prefix `pu1.`. The tasks hold each hostile test of decision 6.
- Conflict: none.

**ADR 280: Milestone 7: high availability on one database.** Owner-tagged (all decisions).

- Changed by: ADR 281, 286, 298, 302. Current rule: this ADR, with ADR 281, 286, 298, 302.
- Quote: "Milestone 7 makes one installation run active-active: two or more `opendustpan serve` instances behind one load balancer, on one PostgreSQL database and one S3-compatible object store."
- Effect: every instance reads the same session key ring from the database. A URL that one instance issues verifies on each instance.
- Conflict: none.

**ADR 322: No migrations or compatibility code before the first tag.** Owner-tagged: decisions 1, 2.

- Changed by: ADR 325, 326, 362. Current rule: this ADR, with ADR 325, 326, 362.
- Quote: "Until the first tag, no pull request writes migration, upgrade, compatibility, alias or data-conversion code for a schema or an API shape that no tag shipped."
- Effect: the new key table goes into the baseline migration of each dialect. No numbered migration.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026: stable IDs, ...** Owner-tagged (title carries owner decisions).

- Changed by: ADR 363 extends decision 2. Current rule: this ADR, with ADR 363.
- Quote (decision 1, owner, 2026-11-08): "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it. A name is a label for people only."
- Effect: the signed payload holds the namespace ID and the principal ID, not names.
- Conflict: none.

**ADR 73: Until 1.0, a change can break everything except the tool-compatible APIs.** Not owner-tagged.

- Changed by: ADR 322. Current rule: this ADR, with ADR 322.
- Effect: the two discovery routes are new routes of a tool-compatible API. They follow the shapes that the Pulumi CLI reads (`apitype.PackageMetadata`, `apitype.ListPackagesResponse`). The e2e suite pins them with the real CLI.
- Conflict: none.

**ADR 74: No phone-home, ever.** Not owner-tagged. Current rule: this ADR, with ADR 315.

- Effect: the server and `opendustpan registry plugin install` send nothing to a destination that the operator did not name. The command calls the configured server and the local `pulumi` binary only.
- Conflict: none.

**ADR 214: A user-facing feature needs its docs page in the same pull request.** Current rule: this ADR, with ADR 315.

- Effect: each implementation pull request that makes a path reachable changes `docs/registry/pulumi-plugins.md` in the same pull request.
- Conflict: none.

RFC 137 recommended option 2. The owner chose option 3 and fallbacks A and B on
2026-12-16. This change implements that decision. The owner writes the ADR
after acceptance.

## Adversarial second pass

Not run yet. `openspec/project.md` asks a model of another provider for this
pass before the gate. The author cannot run it from this session. The pull
request body asks for it.

## Open questions

none

Questions considered and answered:

0. May the URL key come from the session key? Yes. The owner decided it on
   2026-12-16, and ADR 420 records it and changes the words of ADR 217
   decision 1 and ADR 297 decision 10. The change waits for ADR 420 (pull
   request #5100) and the session key ring to land.

1. Does `--server` skip the registry lookup? Yes. Source and real CLI (see
   Evidence). The docs say not to use `--server` for a private plugin.
2. Does `pulumi up` auto-install use the registry lookup? No, it uses the
   download URL of the SDK (see Evidence). The docs say to run
   `pulumi plugin install` first. The `packages` of `Pulumi.yaml` may go
   through the resolver of the language host. The e2e step of task 6.4 records
   what the real CLI does, and the docs page states the result.
3. Where does the signature go? In a path segment, because the CLI appends the
   archive name to the path (see Evidence). Not in a query string.
4. How long is a URL valid? 300 seconds plus 60 seconds of skew, the same as the
   provider file URLs of the OpenTofu registry protocol. Fixed, with the
   effective value in the API. Expiry is checked when the request arrives, not
   during the stream, so a slow download of 512 MiB completes.
5. Where is the signing key, and what does a rotation do? The owner decided
   on 2026-12-16: HKDF from the version of the session key ring that seals
   now, label `opendustpan plugin-download-url v1`, key ID in the token. The
   verifier accepts any version that is not retired. A new version does not
   end issued URLs. A retirement ends the URLs of that version within 1
   minute, and it also ends the console sessions of that version.
6. What does a `deprecated` version do? ADR 345 names the state but gives it no
   behavior, and `artifact-registry-lifecycle-cli` ships three marks
   (`published`, `yanked`, `revoked`) with no `deprecated`. This change resolves
   `deprecated` as `published` and says so on the docs page. When a later change
   gives `deprecated` a behavior, it changes the discovery rule with it.
7. Can a URL of one plugin download another? No. The payload names the
   namespace ID, the plugin and the version, and the handler compares them with
   the archive name in the path.
8. Does a grant revoke stop a URL that was issued before it? Yes. The download
   checks again that the issuing principal holds `registry:read` on the
   namespace. A revoke of the access token alone does not stop the URL. It
   stays valid until its expiry (at most 360 seconds). The docs say so.
9. A private plugin with a bare name such as `random`? The CLI never asks the
   registry for it. The docs use the `<namespace>/<name>` form everywhere. The
   server cannot change the behavior of the CLI, and a server copy of the
   CLI's list would go out of date with each CLI release.
10. Who may see that a plugin exists? Only a caller with `registry:read` in the
    namespace. Every other refusal is 404 with the same text.
11. Does the signed URL put a credential in the audit log or a log? No. The
    token segment goes to no log line, audit entry, metric label or error text
    of the server. A test scans each of them after a download and after each
    refusal.

Drafted by an agent from the owner decisions of 2026-12-16, RFC 137, the
Pulumi CLI source at `pulumi/pulumi@61cf895` and a run of the real Pulumi CLI
3.268.0.
