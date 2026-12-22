---
version: 4
---

Issue: #4108.

## Why

**Persona: namespace administrator.** A namespace administrator publishes private providers and modules and then finds a bad version. The administrator tries to pull the version from the index without breaking pinned builds, or to block a harmful version at once, and to list releases and keys for recovery.

The user path this change must make work:

1. **CLI.** Run release list, release show, and keys list to inspect the namespace registry.
2. **API.** Deprecate or revoke a bad version through the management API with a reason. Yank a Pulumi plugin version. A provider or a module version has no yank (ADR 422).
3. **E2e.** Run tofu init over TLS with a personal token that holds the manage grant. Confirm that a deprecated pin installs and prints the warning, that a yank of the provider is refused and the pin still installs, and that a revoked pin is refused. The Pulumi plugin steps use direct HTTP requests: `pulumi plugin install --server` sends no token to a custom plugin server (RFC 137).
4. **Docs page.** Read the registry life cycle docs page.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Show, yank, or revoke of an unknown version fails. | The server answers 404 with code registry.not-found. Run the new list command to see present versions. | `opendustpan registry release list --namespace ns-01` |
| Yank of a provider or a module version fails. | The server answers 422 with code registry.yank-unsupported. Deprecate or revoke the version. | `opendustpan registry release revoke --help` |
| Download of a revoked version fails. | The server answers 409 with code registry.version-revoked and names the version. Run the new list command to see present versions. | `opendustpan registry release list --namespace ns-01` |
| List without the read grant fails. | The server answers 403 with code forbidden. Ask a namespace administrator for the registry read grant. | `opendustpan registry release list --namespace ns-01` |

Evidence for the claims above:

- ADR 269 defines yank as out of the index but downloadable and revoke as blocked, with the record kept. Proof: docs/adr/0269-private-providers-and-modules-are-uploaded-as-the-archive-set.md decision 11
- ADR 345 changes the life cycle of a version to four states. Proof: docs/adr/0345-an-artifact-version-has-four-states.md, listed in the chain of docs/adr/0269-private-providers-and-modules-are-uploaded-as-the-archive-set.md
- Registry routes for keys, providers, modules and uploads exist on main. Proof: route table: GET/POST /api/dustpan/v1/namespaces/{}/registry/keys and GET /api/dustpan/v1/namespaces/{}/registry/providers
- ADR 257 keeps serving through the tools own protocols and adds no OCI endpoint. Proof: docs/adr/0257-the-tools-own-registry-protocols-first-no-oci-endpoint.md decisions 1 and 2

## What Changes

- Add revoke with blocked download for provider, module, and plugin releases, and yank with continued download for plugin releases. Refuse a yank of a provider or a module release (ADR 422).
- Add registry release list, release show, and keys list operations with namespace scope.
- Add new CLI command group `opendustpan registry` with commands `opendustpan registry release list --namespace ns-01`, `opendustpan registry release show`, and `opendustpan registry keys list`, generated from the API description.
- Use the four states of ADR 345 and the transitions of ADR 419. Add deprecate, yank and revoke commands. Show published and deprecated versions by default and all four states with `--include`.
- Require `registry:manage` for state changes and `registry:read` for release and key reads. Keep `registry:manage-keys` for key changes.

Out of scope:

- Publish, upload, signature checks, and checksum checks from earlier parts.
- Curated upstreams.
- Console catalog and create form.
- OCI endpoint.
- Undo of revoke.

Depends on:

- `artifact-registry-private-pulumi-plugins` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- A revoked pin breaks `tofu init` and the error names no replacement.
- The list hides old states and recovery needs the include flag.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Registry error codes exist, including registry.not-found. (`internal/errcode/catalog_registry.go:25`)
- Registry error code registry.key-exists exists on main. (`internal/errcode/catalog_registry.go:15`)
- Object authorization is checked at point of use. (`pkg/access/access_test.go:1592 (TestRevokeChecksTheObject)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 257: Providers and modules: the tools' own registry protocols first, and no OCI endpoint now** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The tools' own protocols. When OpenDustpan serves providers and modules, it serves them through the HTTP protocols of the tools: the provider network mirror and the module registry protocol for OpenTofu, the provider registry protocol for providers that a team publishes under the host of the server, and the plugin download URL for the Pulumi CLI. RFC 10 and RFC 93 keep the order of these, the curation and the routes."
- Effect: Yank and revoke change only the index and download answers of the tool protocols. No OCI endpoint is added.
- Conflict: none.

**ADR 269: Private providers and modules: own providers first, uploaded as the archive set** (not owner-tagged).

- Decisions that apply: 6 (current), 11 (changed).
- Changed by: ADR 345 changes decision 11. Chain to the end: ADR 345.
- Current rule: this ADR, with ADR 345.
- Quote: "No cross-namespace reads. A namespace never reads the registry of another namespace (question 4)."
- Quote: "Life cycle. A "yank" takes a version out of the index and keeps it downloadable, so a lock file still works. A "revoke" blocks the version. Both keep the record (question 10)."
- Effect: Yank removes the version from the index and keeps download. Revoke blocks download. Both keep the record. Reads stay inside one namespace.
- Conflict: none.

**ADR 345: An artifact version has four states** (owner-tagged (all decisions)).

- Decisions that apply: the ADR as a whole.
- Changed by: ADR 419 extends decision 1. Current rule: ADR 345 with ADR 419.
- Quote: "The state of an artifact version is `published`, `deprecated`, `retracted` or `revoked`."
- Effect: Yank means retracted.
- Conflict: none.

**ADR 419: Registry version transitions and grants** (owner-tagged, all decisions).

- Decisions that apply: 1 to 4. Changed by: -. Current rule: this ADR.
- Quote: "A yank sets the state to `retracted`."
- Effect: Apply the same transitions, grants and listing rules to providers, modules and Pulumi plugins, with the change of ADR 422.
- Conflict: none.

**ADR 422: OpenTofu providers and modules have no yank** (owner-tagged, all decisions).

- Decisions that apply: 1 to 3. Changes: ADR 419 decision 1. Current rule: this ADR, with ADR 419.
- Quote: "The server refuses a yank (a move to `retracted`) of a provider or a module version."
- Effect: The yank route answers 422 with code registry.yank-unsupported for a provider or a module and writes one refused audit entry. Plugins keep the yank.
- Conflict: none.

## Open questions

none
