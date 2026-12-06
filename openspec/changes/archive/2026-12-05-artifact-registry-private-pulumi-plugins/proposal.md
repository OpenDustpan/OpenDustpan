---
version: 3
---

Roadmap: `docs/roadmap.md:379` (Serve private Pulumi plugins for download.).

Issue: #4110

## Why

**Persona: developer.** A Developer publishes a private Pulumi resource plugin to the team registry and downloads it from the plugin download URL with a personal access token, with a clear refusal when the archive is bad.

The user path this change must make work:

1. **API.** Publish the private plugin archive set through the registry publish API with a personal access token.
2. **Download.** Request the plugin download URL with the personal access token; the server streams the archive. The Pulumi CLI install command is not part of this change: the CLI sends no token to a custom server, so a private route has no credential for it (follow-up RFC).
3. **Docs page.** Read the publish and install page when a download is refused.
4. **E2e.** Run the e2e publish and download of a private Pulumi plugin over TLS with a personal access token.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Plugin archive in the blob store fails its checksum at download. | 403 that says "stored archive fails its checksum", names the plugin and version and names the publish API call that fixes it; no archive bytes are sent, and an audit entry records the refusal. | `curl --fail --header "Authorization: token $OPENDUSTPAN_TOKEN" --output <file> <plugin-download-url>` |
| Unknown plugin name, version, OS, or arch is requested. | 404 that names the plugin, version, OS, and arch and names the publish call `PUT .../registry/plugins/{name}/versions/{version}`. No list route exists. | `curl --fail --header "Authorization: token $OPENDUSTPAN_TOKEN" --output <file> <plugin-download-url>` |
| Download request has no valid token or no read access. | 401 for a missing or invalid token and 404 for a token without read access or for another namespace, to avoid leaking existence; check the token and grants. | `opendustpan status` |

Evidence for the claims above:

- Milestone step 4 asks the Pulumi CLI to get a resource plugin from the registry and refuses a bad signature or checksum. Proof: Roadmap step: The Pulumi CLI gets a resource plugin from it. A provider with a bad signature or a bad checksum is refused.
- This part covers only private Pulumi plugin download and reuses publish, grants, audit, and refusal rules. Proof: Roadmap split scope in context pack: This part publishes and serves private Pulumi plugins through the plugin download URL. It reuses the publish API, grants, audit, and refusal rules from earlier parts.
- Yank, revoke, and CLI reads belong to the last registry part, not this part. Proof: Roadmap split scope in context pack: It leaves yank, revoke, and CLI reads to the last part.
- The registry publish routes for providers exist on main under the namespace registry path. Proof: Pack main list: route GET/PUT /api/dustpan/v1/namespaces/{}/registry/providers/{}/versions/{}
- The provider publish accepts only provider releases, so a plugin needs its own kind and publish checks. Proof: the main facts below.

## What Changes

- Add the NEW kind `plugin` (`registry.KindPlugin`, NEW) next to the provider and module kinds. A Pulumi plugin release is a release of that kind with one `.tar.gz` archive for each platform, a checksums file, a signature file and the fingerprint of the signing key.
- Publish refuses a plugin set with a bad signature or a bad checksum, so the server never stores a bad release. The server stores no verdict.
- Serve private Pulumi plugins through the plugin download URL per namespace. Before the first byte, the server reads the blob and checks its SHA-256 against the stored archive SHA-256.
- Add a plugin publish route that reuses the staging upload, the per-namespace trusted keys, grants and audit of the provider publish; add no new opendustpan registry CLI command in this part.
- The plugin download route is a new route under the namespace registry path, and the e2e pins the URL template that the route documents.

Out of scope:

- Yank and revoke actions of plugin versions
- Life-cycle states beyond published
- Registry read commands of the CLI
- Curated upstreams of public artifacts
- OCI endpoint
- New opendustpan registry CLI commands
- Install of a private plugin with the Pulumi CLI `plugin install` command (the CLI sends HTTP basic credentials only from the URL user info, never a token; a follow-up change after RFC 137)

Depends on:

- artifact-registry-private-provider
- `artifact-registry-private-module` (the part before it in the split)

## Usability

Where the path still costs the person time or surprises them:

- The error for a refused plugin download must name the plugin, version, and the publish API call that fixes it.
- The docs page must show the exact publish and download requests so the first download works without guesswork, and must say that the Pulumi CLI install command does not work with a private route yet.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- Registry refusal error code for bad signature already exists. (`internal/errcode/catalog_registry.go:25 (registry.signature-invalid)`)
- Registry refusal error code for untrusted key already exists. (`internal/errcode/catalog_registry.go:27 (registry.signature-untrusted-key)`)
- Registry refusal error code for not found already exists. (`internal/errcode/catalog_registry.go:21 (registry.not-found)`)
- Registry refusal error code for invalid archive already exists. (`internal/errcode/catalog_registry.go:9 (registry.invalid)`)
- The address check accepts the kinds provider and module only. (`pkg/registry/registry.go:131 (Address.Validate)`)
- The archive set check refuses an address that is not a provider. (`internal/registry/releasecheck/releasecheck.go:128 (Check)`)
- The publish request check builds a provider address. (`internal/registry/service/publish.go:361 (checkRequest)`)
- The publish measure step refuses an archive that is not a zip file. (`internal/registry/service/unpack.go:52 (requireZip)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 257: Providers and modules: the tools' own registry protocols first, and no OCI endpoint now** (not owner-tagged).

- Decisions that apply: 1 (current), 2 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "and the plugin download URL for the Pulumi CLI."
- Quote: "No OCI endpoint now. OpenDustpan serves no OCI Distribution API. It is not an OCI registry."
- Effect: Change serves private Pulumi plugins only through the plugin download URL and adds no OCI endpoint.
- Conflict: none.

**ADR 269: Private providers and modules: own providers first, uploaded as the archive set** (not owner-tagged).

- Decisions that apply: 2 (current), 4 (current), 6 (current), 7 (current).
- Changed by: ADR 345 changes decision 11. Chain to the end: ADR 345.
- Current rule: this ADR, with ADR 345.
- Quote: "No cross-namespace reads. A namespace never reads the registry of another namespace (question 4)."
- Quote: "No re-signing. The server does not sign what it serves (question 5)."
- Effect: Change reuses upload as archive set with checks at upload, registry-safe names, no cross-namespace reads, and no re-signing. Life-cycle states ship in the last registry part.
- Conflict: none.

**ADR 13: Separate tool models; shared access control and inventory** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 19, 41, 150, 247, 265 and 337 change other parts. Chain to the end: none for this rule.
- Current rule: this ADR, with ADR 19, 41, 150, 247, 265, 337.
- Quote: "A model forced over both ends up fitting neither protocol, and each mismatch"
- Effect: Change gives a Pulumi plugin release its own kind, so a provider release of OpenTofu and a plugin release of the Pulumi CLI share no archive format.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- How is a private plugin fetched? Through the plugin download URL named in ADR 257 decision 1, with an access token; no OCI endpoint per ADR 257 decision 2. The CLI install command waits for an RFC.
- Does download re-check the signature? No. Publish checks the signature and the checksums (ADR 269 decision 2), and the server stores no verdict. At download, the server checks the blob SHA-256 against the stored archive SHA-256 before it sends any byte.
- Is a Pulumi plugin a provider release or a release of its own kind? Decision (project lead, 2026-11-30): its own kind, `plugin`. Reason: each tool keeps its own model (ADR 12, ADR 13). An OpenTofu provider release and a Pulumi plugin release do not share an archive format, so the address check, the publish check and the read paths refuse the wrong format for each kind with an allowlist.
- Does the server store a verdict for a plugin release? Decision (project lead, 2026-11-30): no. Publish refuses a bad signature or a bad checksum, so no bad release is stored. A stored archive that later fails its checksum is refused at download with 403.
- Can one namespace download the plugin of another namespace? No; ADR 269 decision 6 forbids cross-namespace reads.
- Does this part handle yanked or revoked states? No; they ship in the last registry part.
- Is the URL template an open question that blocks the build? No. The route is new and owned by this change, so the change defines its template and the e2e proves it with an HTTP request.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
