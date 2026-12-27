# Publish a provider with its h1 hash and protocol versions

This guide shows how a namespace administrator publishes one provider version
to the private registry, and what to do when the server refuses the publish.
The server unpacks each archive, computes its h1 hash, and reads the plugin
protocol versions from the manifest file of the release. For the full list of
rules, see [Publish a provider or a module to the private registry](private-registry.md).

For a namespace such as `Team_A`, use its name for keys and uploads.
For the PUT that publishes the version and the source that installs it,
use [the ID of the namespace](private-registry.md#use-an-address-that-never-changes) in place
of `acme`.

## What you need

- A token with the action `registry:publish` on the namespace `acme`.
- A trusted signing key in the namespace. See step 1 of
  [the registry guide](private-registry.md#step-1-register-the-public-signing-key).
- The files of the release: the zip archive, the checksums file, the detached
  signature of the checksums file, and the manifest file
  `terraform-provider-payments_1.0.0_manifest.json`. List the manifest file in
  the checksums file.

## Check the limits before you upload

Use a token with `registry:read` on the namespace. Replace the host and
`acme` with your server and namespace.

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/limits
```

The server returns a number (`value`) and a unit (`unit`) for each limit.
If you get 403, ask the namespace administrator for `registry:read` and
run the command again.

| Field | What the server checks | Limit |
| --- | --- | --- |
| `request` | One file per upload | 536870912 bytes (512 MiB) |
| `unpacked` | All files in one unpacked archive | 67108864 bytes (64 MiB) |
| `files` | Files in one archive | 1024 files |
| `file` | One unpacked file | 16777216 bytes (16 MiB) |
| `expansion` | Unpacked bytes divided by compressed bytes as the server reads the archive | 100 to 1 |
| `manifest` | The separate manifest file | 65536 bytes (64 KiB) |

## Step 1: upload the four files

Upload each file. Each answer holds an upload token:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_SHA256SUMS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_SHA256SUMS.sig https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_linux_amd64.zip https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_manifest.json https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

## Step 2: publish the version

Name the files by role. The `protocols` list must be the same as the list in
the manifest file. This request states `6.0`, and the manifest file lists
`5.0`, so the server refuses it:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X PUT -H @- -d '{"protocols": ["6.0"], "files": [{"role": "sums", "name": "terraform-provider-payments_1.0.0_SHA256SUMS", "upload": "<sums-token>"}, {"role": "signature", "name": "terraform-provider-payments_1.0.0_SHA256SUMS.sig", "upload": "<signature-token>"}, {"role": "archive", "name": "terraform-provider-payments_1.0.0_linux_amd64.zip", "upload": "<archive-token>"}, {"role": "manifest", "name": "terraform-provider-payments_1.0.0_manifest.json", "upload": "<manifest-token>"}]}' https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/providers/payments/versions/1.0.0
```

The answer is 400 with the code `registry.invalid`. The server stores nothing,
and it removes the uploaded files. Upload the four files again:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_SHA256SUMS https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_SHA256SUMS.sig https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_linux_amd64.zip https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- -H "Content-Type: application/octet-stream" --data-binary @terraform-provider-payments_1.0.0_manifest.json https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

Then send the request with the protocol versions of the manifest file:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X PUT -H @- -d '{"protocols": ["5.0"], "files": [{"role": "sums", "name": "terraform-provider-payments_1.0.0_SHA256SUMS", "upload": "<sums-token>"}, {"role": "signature", "name": "terraform-provider-payments_1.0.0_SHA256SUMS.sig", "upload": "<signature-token>"}, {"role": "archive", "name": "terraform-provider-payments_1.0.0_linux_amd64.zip", "upload": "<archive-token>"}, {"role": "manifest", "name": "terraform-provider-payments_1.0.0_manifest.json", "upload": "<manifest-token>"}]}' https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/providers/payments/versions/1.0.0
```

The answer is 200. The server stored the h1 hash of the unpacked archive with
the release.

## Step 3: install the provider

Run `tofu init` in a project that needs the provider. OpenTofu installs the
provider and checks its signature and its hash.

## Errors

| Code | Status | Cause | What to do |
| --- | --- | --- | --- |
| `registry.invalid` | 400 | The `protocols` list is not the list of the manifest file, or the manifest file breaks a rule. | Send the protocol versions of the manifest file. Publish again, then run `tofu init`. |
| `registry.bad-archive` | 400 | The archive is not a zip file, holds an unsafe path or a symbolic link, or passes a size, count or ratio limit. The error names the failed limit. | List the archive with `unzip -l`. Pack it again, publish again, then run `tofu init`. |
| `registry.version-exists` | 409 | The version exists with other files. A change of the archive changes its h1 hash. | Publish a new version with the changed archive, then run `tofu init`. |

A publish without the manifest file must state at least one protocol version
in `protocols`.
