## Context

Private Pulumi plugin download reuses the staging upload, the per-namespace trusted keys, the grants and the audit of earlier registry parts. A plugin is a release of its own kind. The route is new, so this change defines its URL template: a namespaced path with name, version, OS and arch segments. The Pulumi CLI reaches it through its plugin server setting, and the e2e pins the template.

## Decisions

1. **A separate kind (decision of the project lead, 2026-11-30).** Add `registry.KindPlugin` ("plugin") next to `registry.KindProvider` and `registry.KindModule` in `pkg/registry/registry.go`. A Pulumi plugin release is a `registry.Release` of that kind, with one `registry.Archive` for each platform. Reason: each tool keeps its own model. An OpenTofu provider release and a Pulumi plugin release do not share an archive format, so the address check, the publish check and the read paths refuse the wrong format for each kind with an allowlist.
2. **Address rules for the kind.** `Address.Validate` accepts `KindPlugin` with an empty system. The name uses the registry-safe subset that a provider name uses: lowercase letters, digits and single dashes, no dash at the start or the end, at most 64 characters. The namespace rule does not change. A plugin name that is outside the subset cannot publish.
3. **Release rules for the kind.** A plugin release has a checksums file, a signature file, the SHA-256 of both, and the fingerprint of the signing key, all required as on a provider. It has no protocol versions and no manifest file. Each archive has the platform `<os>_<arch>` (`[a-z0-9]+_[a-z0-9]+`) and the file name `pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`. The check builds the expected prefix `pulumi-resource-<name>-v<version>-` from the address and the version, and the rest of the file name must be `<os>-<arch>.tar.gz` with the same `<os>` and `<arch>` as the platform. The checksums file is `pulumi-resource-<name>-v<version>_SHA256SUMS` and the signature file is the same name with `.sig`. An archive with the name of the checksums file or of the signature file, a repeated name and a repeated platform are refused, as for a provider. The H1 digest of a plugin archive is empty.
4. **Publish refuses a bad set; the server stores no verdict.** The plugin publish route stages through the existing upload, then checks that each archive is a gzip stream of a tar archive by content, checks the signature against the trusted keys of the namespace before it parses the checksums file, and checks each archive SHA-256 against the checksums file. A bad signature, an untrusted key or a bad checksum is refused as for a provider, so no bad release is stored. The release has no verdict field.
5. **Download checks the blob before the first byte.** The service opens the blob of the stored archive, reads it through a SHA-256 hash and compares the digest with the stored `Archive.SHA256` before it sends any byte. On a mismatch, the handler sends 403 with the text "stored archive fails its checksum" that names the plugin and the version and the publish call that fixes it, sends no archive bytes and writes an audit entry. A missing blob and a store error also send no bytes and write an audit entry. The check holds the archive in a file or a bounded buffer that the size limit of the archive bounds, so the server sends the bytes it checked.
6. **New plugin routes.** Add a plugin publish route and a plugin download route under the namespace registry path, separate from the provider routes, with the registry publish and read actions and audit entries on success and on each refusal.
7. **Basic credential on the plugin download route only.** The Pulumi CLI sends HTTP Basic credentials only from the user info of the server URL, so a private plugin install needs them. The handler in `internal/api/registry/plugin.go` parses them for the plugin download route. The token is the password, the user name is ignored (the rule of the OpenTofu HTTP backend), and the token goes through the same authentication and the same registry read check as the existing schemes. The existing guard `route.Guard` does not change, so every other route refuses Basic. A bad or missing credential gets 401 with `WWW-Authenticate: Basic realm="OpenDustpan"` and an audit entry. The exposure of a token in a URL is named in the docs page, which recommends a read-only token (decision of the project lead, 2026-11-30).

## Structure

Unexported type pluginDownload with unexported fields for namespace ID, release ID, and verified digest; only its constructor builds a value from a `registry.Release` (`pkg/registry/registry.go:298`) and the constructor refuses a release of another kind and an archive whose blob fails the check of decision 5. The type goes in the NEW file `internal/registry/service/plugin.go`.

## Risks

- A corrupt stored archive reaches the Pulumi CLI when download skips the blob checksum check.
- A provider archive is stored as a plugin, or a plugin archive as a provider, when a read path skips the kind check.
- One namespace reads the plugin of another namespace through a guessed URL.

## Diagrams

After this change:

```mermaid
flowchart LR
  CLI["Pulumi CLI install"] --> HDL["plugin download handler"]
  HDL --> AUTH["token and grant check"]
  AUTH --> SVC["registry service resolve"]
  SVC --> STORE["release rows and blobs"]
  HDL --> AUD["audit log"]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| integrity | 100 | percent of streamed bytes matched against stored SHA-256 | plugin archive download per version, OS, and arch |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Client["Pulumi CLI - untrusted"]
CLI["install command"]
end
subgraph Boundary1["TLS plus auth boundary"]
HDL["download handler"]
AUTH["token plus grant check"]
end
subgraph Server["Server trust zone"]
SVC["registry service"]
STORE["release rows plus blobs"]
AUD["audit log"]
end
CLI-->HDL
HDL-->AUTH
AUTH-->SVC
SVC-->STORE
HDL-->AUD
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| TLS plus auth boundary | S | Spoofed caller guesses a plugin URL of another namespace to fetch private archives. | boundary check | Reject names outside the registry-safe subset and unknown OS or arch values at the boundary before any store read. | Send uppercase names, path traversal segments, and unknown OS values direct at the route and show rejection with no store read. |
| TLS plus auth boundary | S | Spoofed caller guesses a plugin URL of another namespace to fetch private archives. | encode or contain | Serve archives only as octet-stream with no path or header reflection and scope every resolve to the request namespace ID. | Request namespace B archive with namespace A URL and show 404 with no bytes and no reflected path. |
| TLS plus auth boundary | S | Spoofed caller guesses a plugin URL of another namespace to fetch private archives. | limit | Limit archive size at publish and connection time at the handler. | Request oversized and slow reads and show refusal or timeout with bounded memory. |
| TLS plus auth boundary | S | Spoofed caller guesses a plugin URL of another namespace to fetch private archives. | authorize at point of use | Require valid access token and registry read grant on the namespace; otherwise answer 401 or 404 with no bytes. | Replay a missing, expired, and cross-namespace token direct at the download route and show 401 or 404 with no bytes. |
| TLS plus auth boundary | S | Spoofed caller guesses a plugin URL of another namespace to fetch private archives. | fail closed | Check the blob SHA-256 against the stored archive SHA-256 before the first byte; refuse a mismatch with 403 and no bytes. | Corrupt the stored blob with blobfault and request bytes direct; show 403 with no bytes and an audit entry. |
| TLS plus auth boundary | S | A forged or malformed Basic credential gets a plugin archive, or its secret reaches a log. | boundary check | Allow only the form `Basic <base64 of user:password>` on the plugin download route; refuse a malformed value, an empty password, a CR or LF and a header over the size limit. | Send a malformed value, an empty password, a CR and an LF, and an oversize header direct at the handler and show 401 with `WWW-Authenticate: Basic` and no store read. |
| TLS plus auth boundary | S | A forged or malformed Basic credential gets a plugin archive, or its secret reaches a log. | encode or contain | Strip CR and LF from any header text written to a log or an audit entry and write no credential to either. | Send a Basic value with a CR or LF and a known token and show that no log line and no audit entry holds the token. |
| TLS plus auth boundary | S | A forged or malformed Basic credential gets a plugin archive, or its secret reaches a log. | limit | Cap the header size before the base64 decode, with no retry loop. | Send a header over the limit direct and show refusal before the decode. |
| TLS plus auth boundary | S | A forged or malformed Basic credential gets a plugin archive, or its secret reaches a log. | authorize at point of use | Give the password to the same token authentication and the same registry read check as an `Authorization: token` header; the existing guard `route.Guard` stays unchanged. | Send a non-PAT token and a personal access token of another namespace direct at the service read and show 401 or 404 with no bytes. |
| TLS plus auth boundary | S | A forged or malformed Basic credential gets a plugin archive, or its secret reaches a log. | fail closed | Answer 401 with `WWW-Authenticate: Basic realm="OpenDustpan"` and a refused-download audit entry for a bad or missing credential, and refuse Basic on every other route. | Send the same Basic header to a provider route and show 401 with no bytes. |
| Server trust zone | T | Tampered archive bytes or verdict row reach the Pulumi CLI as a trusted plugin. | boundary check | Validate namespace, name, version, OS, and arch against stored values before blob read. | Send hostile version and arch strings with null bytes and separators and show 404 with no blob read. |
| Server trust zone | T | Tampered archive bytes or verdict row reach the Pulumi CLI as a trusted plugin. | encode or contain | Match the blob bytes against the stored SHA-256 before the first byte and refuse on mismatch; record success and refusal in the audit log. | Corrupt one stored byte and show a 403 with no bytes plus a failed-download audit entry. |
| Server trust zone | T | Tampered archive bytes or verdict row reach the Pulumi CLI as a trusted plugin. | limit | Bound blob read size and stream time and stop the stream on store errors. | Inject a slow and failing blob read and show an aborted stream with bounded server memory. |
| Server trust zone | T | Tampered archive bytes or verdict row reach the Pulumi CLI as a trusted plugin. | authorize at point of use | Scope every resolve to the request namespace ID and refuse cross-namespace names with 404. | Request namespace B archive with namespace A URL and show 404. |
| Server trust zone | T | Tampered archive bytes or verdict row reach the Pulumi CLI as a trusted plugin. | fail closed | Treat a release of another kind, a missing blob and a store error as refusal with no bytes and write a failed-download audit entry. | Delete the blob of a published version and request it; show an aborted download and a failure audit entry. |

## Contracts

**registry.Release** (`pkg/registry/registry.go:298`, on main)

- Invariant: Release belongs to one namespace and never moves across namespaces.
- Invariant: Stored SHA-256 and signature verdict never change after publish.

**Service** (`internal/registry/service/service.go:112`, on main) gains two NEW methods in the NEW file `internal/registry/service/plugin.go`. On main, `Service.Release`, `Service.Open` and `Service.OpenFile` serve the files of a provider release by SHA-256.

- `ResolvePluginArchive` (NEW): pre: Caller holds registry read access on the namespace. Post: Returns one stored archive of a release of kind plugin for namespace, name, version, OS, arch or refuses.
- `StreamPluginArchive` (NEW): pre: The release is of kind plugin. Post: Sends no byte before the blob SHA-256 equals the stored archive SHA-256; returns `ErrIntegrity` (`internal/registry/service/service.go:72`, on main) on a mismatch; sends the checked bytes only. The plugin handler maps `ErrIntegrity` to 403.
- `PublishPlugin` (NEW, in the NEW file `internal/registry/service/publish_plugin.go`): pre: Caller holds registry publish access; the files are staged. Post: Stores one release of kind plugin or refuses a bad signature, an untrusted key, a bad checksum or a bad name; stores no verdict.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Stream plugin archive bytes | Blob store read fails after the check and before the end. | Retry the Pulumi CLI install command; server aborts the connection and records a failed download audit entry. | No complete archive on the client; release record unchanged. |
| Blob check before the first byte | Stored bytes do not match the stored SHA-256. | Publish the archive set again; server sends 403 with no bytes and writes a failed download audit entry. | Download refused and audit entry written. |
