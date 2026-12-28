# Publish a provider or a module to the private registry

This guide shows how a platform team publishes an OpenTofu provider or an
OpenTofu module to OpenDustpan, and how `tofu init` installs it. The registry
holds the providers and the modules that a team builds itself. It does not
copy them from a public registry. For a Pulumi plugin, see
[Publish and install a private Pulumi plugin](../registry/pulumi-plugins.md).

Each version of a provider is signed. The server checks the signature when you
publish, and OpenTofu checks it again when it installs the provider. A module
has no signature: see [Publish a module](#publish-a-module). The server checks
the signature with the OpenPGP library `github.com/ProtonMail/go-crypto`
(version 1.5.2). The project approves each version of the library before an
upgrade.

The paths of the API in this guide are under `/api/dustpan/v1`. See
`docs/reference/registry-api.md` for the list of paths, the actions and the
limits.

## What you need

- The server runs with `--public-url`, for example
  `https://dustpan.example.com`. The registry protocol of OpenTofu works only
  with a public URL. OpenTofu needs an HTTPS address.
- A namespace, for example `acme`.
- A token with the actions `registry:manage-keys` and `registry:publish` for
  the publisher, and a token with `registry:read` for each person or job that
  runs `tofu init`. A token with `registry:manage` deprecates or
  revokes a version (see
  [Manage registry versions](../registry-lifecycle.md)). The role `admin`
  holds all four registry actions. No other built-in role holds
  `registry:publish`, `registry:manage` or `registry:manage-keys`.
- A provider that your build tool packed as an archive set: one zip archive for
  each platform, the checksums file and the detached signature of the
  checksums file. The names are:

  ```text
  terraform-provider-<name>_<version>_<os>_<arch>.zip
  terraform-provider-<name>_<version>_SHA256SUMS
  terraform-provider-<name>_<version>_SHA256SUMS.sig
  ```

- Optional: the manifest file, `terraform-registry-manifest.json`, that your
  build tool publishes next to the archives, for example as
  `terraform-provider-<name>_<version>_manifest.json`. It lists the plugin
  protocol versions of the provider, for example
  `{"version": 1, "metadata": {"protocol_versions": ["5.0"]}}`. When you send
  it, the server stores its protocol versions. When you do not send it, you
  must state the protocol versions in the request. The server does not read a
  manifest inside an archive. See
  [Rules for a manifest file](#rules-for-a-manifest-file).

The name of the provider uses lowercase letters, digits and single dashes. It
does not start or end with a dash, and it has at most 64 characters. The
namespace can use its name if it follows the same rule. For a name such
as `Team_A`, use the [ID of the namespace](#use-an-address-that-never-changes) to publish and
install. The server keeps case, so `Payments` and `payments` stay separate.

## Step 1: register the public signing key

The namespace trusts only the keys that you register. Export the public key
of the signing key pair in ASCII armor, and send it:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -d "{\"armoredPublicKey\": $(jq -Rs . < release-key.asc)}" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/keys
```

The server reads the key and takes the fingerprint from the key. It refuses
these keys, and the error says why:

- a key that holds private key material
- a key that is expired or revoked now, or that cannot sign
- a key that uses DSA or ElGamal, or an RSA key of less than 2048 bits
- text that is not exactly one public key

A namespace holds at most 16 keys. Send the same key again and the server
changes nothing.

## Step 2: publish a version

A publish has two parts. First you upload each file, then you name the files
in one request.

Upload each file. The answer holds a token and the SHA-256 and the size that
the server measured:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @terraform-provider-payments_1.0.0_linux_amd64.zip \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

An uploaded file is not readable. It waits under a staging key until a
publish moves it. The server removes a file that no publish moved after 24
hours.

Name the files and the plugin protocol versions of the provider. Send an
`Idempotency-Key` header, so that a retry after a timeout is safe:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X PUT -H @- \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{
    "protocols": ["5.0"],
    "files": [
      {"role": "sums", "name": "terraform-provider-payments_1.0.0_SHA256SUMS", "upload": "<token>"},
      {"role": "signature", "name": "terraform-provider-payments_1.0.0_SHA256SUMS.sig", "upload": "<token>"},
      {"role": "archive", "name": "terraform-provider-payments_1.0.0_linux_amd64.zip", "upload": "<token>"},
      {"role": "manifest", "name": "terraform-provider-payments_1.0.0_manifest.json", "upload": "<token>"}
    ]
  }' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/providers/payments/versions/1.0.0
```

The `manifest` entry is optional. Without it, `protocols` must list at least
one version.

First the server reads each file again. It refuses an archive that is not a
zip file with 400 and the code `registry.bad-archive`, before it uses the hash
of the archive. Then the server checks the release in this order, and it
refuses the publish at the first check that fails:

1. The signature is valid for the exact bytes of the checksums file, and a
   key of the namespace made it. The server checks the signature before it
   reads one line of the checksums file. The error names the signature file.
2. The checksums file has one line for each archive, in the form that your
   build tool writes: a lowercase SHA-256, two spaces and a file name. A line
   with a path, a repeated name, or a name that is not in the upload is
   refused. When the checksums file has a line for the manifest file, the
   SHA-256 of the manifest file must be the SHA-256 on that line.
3. The SHA-256 that the server computed for each archive is the SHA-256 in
   the checksums file. The error names the archive.
4. The name of each archive gives the provider name, the version and a
   platform. They must match the request.
5. Each archive passes the rules for a provider archive. The server stores
   the h1 hash of the unpacked files of each archive, the hash that
   `tofu providers lock` writes.
6. The manifest file, when you send it, passes the rules for a manifest file
   and lists the same protocol versions as `protocols` in the request. The
   server stores the protocol versions of the manifest file. Without a
   manifest file, the server stores `protocols`.

A file becomes readable only after all six checks pass. The server does not
store the manifest file. A refused publish
leaves nothing that OpenTofu can read, and the server removes the uploaded
files.

A published version never changes. Publish the same files again and the
answer is the same, with no second audit entry. Publish other files for the
same version and the server answers 409. Fix a mistake with a new version.

## Step 3: install the provider

Write the address of the provider with the host of the server and the
namespace:

```hcl
terraform {
  required_providers {
    payments = {
      source  = "dustpan.example.com/acme/payments"
      version = "1.0.0"
    }
  }
}
```

Give OpenTofu a token with `registry:read` in the CLI configuration file:

```hcl
credentials "dustpan.example.com" {
  token = "<token>"
}
```

Run `tofu init`. OpenTofu reads the list of versions, reads the download
document, downloads the archive, and checks the hash and the signature:

```text
- Installed dustpan.example.com/acme/payments v1.0.0 (signed, key ID 276D23ED2E9E5E63)
```

The lock file holds the `zh:` hash of each archive that the server serves.
The server does not unpack an archive, so it serves no `h1:` hash.

OpenTofu downloads the files of a release without the token. The download
document holds signed addresses for them. An address is valid for 300 seconds
and for one file of one release. A server accepts an address up to 60 seconds
after its end, for the difference between the clocks of two servers, so an
address works for at most 360 seconds.

The key of the signed addresses comes from the session key ring (see
[Session keys](session-keys.md)), which each server of the installation reads
from the database. So each server accepts an address that another server
gave out. An address that someone changed, that ended, or that names a retired
session key gets 403 with the code `registry.signature-invalid`, and the
server writes a denied audit entry. Run `tofu init` again to get new
addresses. When the server cannot read the session key ring, the download
document and the files get 503 with `Retry-After: 5`.

Before sending a provider file, the server checks its SHA-256 digest
against the published release. A mismatch returns HTTP 500 and the server
records the refusal in the audit log. A failed read of the stored file also
returns HTTP 500, and the server records the failure in the audit log. The
version can still appear in the index. Provider and plugin downloads share the temporary file limit set by
`--max-plugin-spools`. When all slots are in use, retry the download after
the time in the `Retry-After` header of the HTTP 503 response.

## Use an address that never changes

Write the ID of the namespace in the address, in place of the name. The ID
belongs to one namespace for ever. A name does not promise that, so an address
with the ID is the safer choice for a configuration that many teams keep.

List the namespaces to read the `id`:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/server/namespaces
```

Write the ID in the address of the provider:

```hcl
terraform {
  required_providers {
    payments = {
      source  = "dustpan.example.com/ns-4q2n7xk5b6d3m4p2a7wz/payments"
      version = "1.0.0"
    }
  }
}
```

The address of a module and the provider mirror accept the ID too. OpenTofu
treats the address with the name and the address with the ID as two providers,
so use one of them in a configuration and in its state. The ID does not change
who can read: the token needs `registry:read` on the namespace.

To publish a provider or module, use the ID in place of the name in
the PUT path for a version. For example, for `Team_A`, register the key
and upload the files under `Team_A`. Then use the ID in the PUT path
and in the source address. The token needs `registry:publish` on
`Team_A`. Other management paths and the Pulumi CLI still use the name.

A value of `ns-` and 20 lowercase letters and digits is always an ID here,
never a name. An ID that no namespace has gets 404 with the code
`registry.not-found`, or 403 when the token cannot read the registry of each
namespace. Run the command above to read the ID.
The server refuses a new namespace with a name of this form.

## Install through the provider mirror

As an alternative to the version list and the download document above,
`tofu init` can install the provider through the provider network mirror of
the server. The mirror lists only the versions that the namespace still
serves: a version whose signing key the namespace removed is left out, so
`tofu init` with a version range selects a version that a trusted key signed.
The address in the configuration stays the same.

Add a `network_mirror` block to the CLI configuration file, next to the
credentials of the host:

```hcl
credentials "dustpan.example.com" {
  token = "<token>"
}
provider_installation {
  network_mirror {
    url = "https://dustpan.example.com/v1/mirror/"
  }
}
```

The host of the server must have no port. OpenTofu cannot build a mirror path
from a host that has a port, such as `dustpan.example.com:8443`.

Run `tofu init`. OpenTofu reads the mirror index
`/v1/mirror/dustpan.example.com/acme/payments/index.json`, reads the version
document `/v1/mirror/dustpan.example.com/acme/payments/1.0.0.json`,
downloads each archive from the signed address in the document, and checks
the `zh:` hash and the signature. The token needs the action
`registry:read`, as for the install above. OpenTofu sends the token with the
index and the version document, and it downloads the archives without the
token.

When the mirror answers an error, the one command that helps is:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| An input that the address rule does not allow. | The server answers 400 with a body that names the input. List the published providers with `GET /api/dustpan/v1/namespaces/{namespace}/registry/providers`. | `GET /api/dustpan/v1/namespaces/{namespace}/registry/providers` |
| A bad checksum, a missing signature, or a bad signature at publish. | The server answers 422 with a body that names the bad file or key. List the signing keys with `GET /api/dustpan/v1/namespaces/{namespace}/registry/keys`. | `GET /api/dustpan/v1/namespaces/{namespace}/registry/keys` |
| An unknown address or version. | The server answers 404 with a body that names the address and version. List the versions with `GET /api/dustpan/v1/namespaces/{namespace}/registry/providers/{addr}/versions`. | `GET /api/dustpan/v1/namespaces/{namespace}/registry/providers/{addr}/versions` |

## List the providers of a namespace

A token with `registry:read` lists the providers of a namespace that have at
least one release. The list is in the order of the provider name:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -sS -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/providers?pageSize=50"
```

```json
{"providers": [{"namespace": "acme", "name": "payments"}], "nextPageToken": ""}
```

`pageSize` is a number from 1 to 1000. The default is 100. When more providers
remain, `nextPageToken` holds a value. Send it as `pageToken` in the next request.
`nextPageToken` is empty on the last page. A namespace with no provider answers
an empty list. A `pageSize` or a `pageToken` that is not valid answers 400.

## Remove a key

Remove a key when it is no longer safe:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X DELETE -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/keys/<fingerprint>"
```

The releases that the key signed stay in the record. The management list
`GET .../registry/providers/{name}/versions` shows them with `"served": false`.
The registry stops serving them, because the download document must name the
key that signed the release. The version list of the registry protocol does
not show them, so `tofu init` selects
an older version that a trusted key signed. If you pin one of these versions,
`tofu init` fails. Register the key again to serve them again.

A signed address that the server gave out before the removal stays valid for
its 360 seconds at most. After that time the registry serves no file of these releases.

Always remove a revoked key. Do not update it: the registry has no route to
replace the bytes of a key, and it refuses a key with the fingerprint of a
key that it holds when the bytes are different. The registry checks a
signature against the key bytes that the namespace registered. A key that is
revoked or compromised keeps checking successfully until you remove it from
the namespace, so remove it at once.

A publish of a release that only a removed key signed is refused with 422,
also when you published the same files before the removal.

## When a stored file is damaged

The server checks the size and the SHA-256 of each provider file before it
sends a byte. When the stored bytes of a file do not match, the download fails
with 500. The server then flags the file on the release. Every server that
uses the same database reads the flag.

A release with a flagged file:

- is not in the version list of the registry protocol or in the mirror index.
  `tofu init` selects another version.
- gets 404 for its download document and its mirror version document, also
  when you pin the version or a lock file names it.
- gets 404 for each of its files, also for a file that is intact, and for a
  signed address that the server gave out before the flag.

Each refusal writes a denied audit entry with the reason. The flag writes one
audit entry with the subject `registry-integrity-check`, the reason
`digest mismatch: the server flagged the provider file` and the SHA-256 of the
file in the change `registry.corruptFile`.

The management document shows the flag:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/providers/payments/versions/1.2.0
```

```json
{
  "version": "1.2.0",
  "served": false,
  "notServedReason": "file_corrupt",
  "corruptFiles": ["<sha256 of the damaged file>"]
}
```

`notServedReason` is `file_corrupt` when a file is flagged, `not_indexed` for a
retracted or revoked release, and `key_removed` when the namespace no longer
trusts the signing key. When more than one cause applies, the first cause in
this order shows. It is empty for a release that the registry serves.

To recover:

1. Find the cause of the damage in the blob store, for example a failed disk or
   a write by another process.
2. Publish a new version of the provider from your build. The registry serves
   it at once.
3. Update the version constraints and the lock files that pin the flagged
   version.

The flag stays on the release, also after you fix the blob or restore a
backup: a backup holds the flags too. This release has no route to remove a
flag.

## Publish a module

A module is one archive. The registry stores the archive as you send it, and
`tofu init` downloads it from OpenDustpan and unpacks it.

You need a token with the action `registry:publish`. A module has no
signature and no signing key, so the namespace needs no key. OpenTofu has no
signature for a module, and the server cannot see who built the archive. The
check of the publisher is the token. The audit entry of the publish names the
token and the SHA-256 of the archive.

The archive is a zip file or a tar.gz file. The server reads the first bytes
of the file to find the format, and not the name. Put the files of the module
at the root of the archive, as they are in the module directory.

The name of the module uses lowercase letters, digits and single dashes. The
system is the target system, for example `aws`. It uses lowercase letters and
digits only. The name of a namespace follows the rule for a provider.

First upload the archive. This is the same route as for a provider:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @vpc.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

Then name the upload and the version. Send an `Idempotency-Key` header, so
that a retry after a timeout is safe:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -X PUT -H @- \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"upload": "<token>"}' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/modules/vpc/aws/versions/1.0.0
```

The server makes the file name of the stored archive from the name, the
system, the version and the format, for example `vpc-aws-1.0.0.tar.gz`. It
does not take a name from the request.

The server reads every entry of the archive before it stores the archive. It
refuses the publish with 422 and the code `registry.module-archive-refused`
when:

- an entry has an absolute path or a segment `..`
- a path has a character outside the allowed set. A path may hold ASCII
  letters, digits and the symbols `-`, `_`, `.`, `+`, `@`, `=` and `,`. The
  server refuses a space, a colon, a backslash, a control character and every
  byte above 0x7f, so a name with a letter such as `é` is refused in all its
  forms
- a segment of a path ends with a dot, is longer than 255 bytes, or has the
  name of a Windows device (`CON`, `PRN`, `AUX`, `NUL`, `COM1` to `COM9` and
  `LPT1` to `LPT9`, in any case and with any extension)
- two entries have one path, with the case of the letters ignored
- a symbolic link has an absolute target or points outside the archive
- the target of a symbolic link passes through another symbolic link or ends at
  one. This covers chains and loops of links
- an entry is below a symbolic link
- the archive holds a hard link, a device or another special file
- the archive holds more than 20,000 entries. For a zip file the server reads
  the count from the end of the file and refuses before it reads the directory
- the entries are more than 1 GiB when unpacked. The server counts the bytes
  that it reads, and it does not use the sizes in the headers.
- the file is not a zip file and not a tar.gz file

A tar.gz file from `git archive` has a pax global header. The server accepts
it as metadata, and it does not use any path or link in it.

The archive file is at most 64 MiB. A refused publish leaves nothing that
OpenTofu can read, and the server removes the uploaded file.

A published version never changes. Publish the same archive again and the
answer is the same, with no second audit entry. Publish another archive for
the same version and the server answers 409. Fix a mistake with a new version.

To use the module, write its address with the host of the server and the
namespace, and run `tofu init`:

```hcl
module "vpc" {
  source  = "dustpan.example.com/acme/vpc/aws"
  version = "~> 1.0"
}
```

OpenTofu asks for the versions of the module, selects the highest version that
fits, and downloads the archive from a signed address. The address is valid for
300 seconds, with 60 seconds for the clocks, as for a provider file. The token for `tofu init` needs the action `registry:read`, as for
a provider.

List the modules of a namespace, and the versions of one module:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/modules
printf 'Authorization: token %s\n' "$DUSTPAN_TOKEN" | curl -H @- \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/modules/vpc/aws/versions
```

## What the registry refuses

The server answers a request for a host other than the host of `--public-url`
with 404, as for a missing provider, and it writes an audit entry. It
compares the host exactly. It does not use a forwarded header. Without
`--public-url` the server does not serve the provider registry protocol.

Every refusal of an authorization check writes an audit entry, as the other
routes do. A publish and a key change write one entry each. The entry of a
publish names the provider, the version, the fingerprint of the key and the
hashes of the checksums file and the signature file. The entry of a module
publish names the module, the version and the hash of the archive.

A refusal of a client that no credential verified uses a limited room of the
limit on entries. See the [runner API reference](../reference/runner-api.md) for the room.

## Rules for a provider archive

The server unpacks each provider archive in memory and refuses the publish
with 400 and the code `registry.bad-archive` when the archive:

- is not a zip file
- holds an entry with an empty name, a name that starts with `/` or `\`, or a
  `..` segment
- holds an entry name with a character other than an ASCII letter, an ASCII
  digit or one of `. _ - + / @ ~ = ,`. This refuses a space, a backslash, a
  newline and every other control character.
- holds a symbolic link
- holds two entries with the same name, also when only the case of a letter
  is different
- uses a compression method other than store or deflate
- passes one of the unpack limits in [Limits](#limits)

An entry named `terraform-registry-manifest.json` in an archive is a file like
the other files. The server does not read it for protocol versions.

To find the cause, list the archive with `unzip -l <archive>`.

## Rules for a manifest file

The server refuses the publish with 400 and the code `registry.invalid` when
the manifest file:

- is larger than the limit in [Limits](#limits)
- is not one JSON object
- has a `version` other than `1`
- lists no protocol version, or a version other than `5.0` or `6.0`
- lists other versions than `protocols` in the request
- has another SHA-256 than its line in the checksums file

A request has at most one manifest file. To find the cause, run
`jq . <manifest file>`.

## Limits

| Limit | Value |
| --- | --- |
| One file | 512 MiB |
| One provider archive when unpacked | 64 MiB |
| One file in a provider archive when unpacked | 16 MiB |
| Files in one provider archive | 1,024 |
| Unpacked size of a provider archive, as a multiple of its compressed size | 100 |
| One manifest file | 64 KiB |
| One module archive | 64 MiB |
| One module archive when unpacked | 1 GiB |
| Entries in one module archive | 20,000 |
| All files of one release | 2 GiB |
| Archives for one version | 64 |
| Trusted keys for one namespace | 16 |
| Validity of a signed file address | 300 seconds, and 60 more seconds for the difference between the clocks of two servers |
| Pulumi plugin downloads at the same time, for the server | 8, set by `--max-plugin-spools` (`DUSTPAN_MAX_PLUGIN_SPOOLS`). A download over the limit gets 503 with `Retry-After` |
| Pulumi plugin downloads at the same time, for one principal | 2, set by `--max-plugin-spools-per-principal` (`DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL`). A provider download with a signed URL has no principal and counts against the server limit only |

## Known limits of this release

- The registry serves modules that you upload. It does not read modules from
  git tags yet.
- A backup holds the records of the releases, the keys and the files of the
  releases. The files of a namespace together have no limit there. The server
  refuses a backup when one file is larger than 512 MiB, because a restore
  refuses the same size. The refusal has the code
  `backup.registry-files-too-large`.
- The registry does not copy a provider from a public registry. To use a
  provider that you do not build, keep using the public registry.
- The registry has no route to remove the flag of a damaged provider file. Publish
  a new version instead.
