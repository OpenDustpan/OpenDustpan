# Publish and install a private Pulumi plugin

This page shows how a platform team publishes a private Pulumi resource plugin
to OpenDustpan, and how a person or a job installs it with the Pulumi CLI or
downloads the archive with an HTTP request. The registry holds the plugins that a team builds itself. It does not
copy them from a public source.

To install a plugin with `pulumi plugin install`, see
[Install with the Pulumi CLI](#install-with-the-pulumi-cli).

Each version of a plugin is signed. The server checks the signature and the
SHA-256 of each archive when you publish. The server checks the SHA-256 of the
stored archive again when you download it, before it sends one byte.

The paths of the API are under `/api/dustpan/v1`.

## Terms

- **Archive set**: the files of one plugin version: one archive for each
  platform, the checksums file and the signature file.
- **Checksums file**: a text file with one line for each archive. A line holds
  the SHA-256 of the archive, two spaces and the name of the archive.
- **Detached signature**: a signature that is in its own file, not in the file
  that it signs. Here the signature file signs the checksums file.
- **ASCII armor**: the OpenPGP text form of a key or a signature. It starts
  with `-----BEGIN PGP`. The server accepts a signature in this form only, and
  a public key in this form only.
- **Fingerprint**: the identifier of a signing key. The answer of the server
  gives it for each key and each published version.
- **Protocol versions**: the plugin protocol versions of a Terraform or
  OpenTofu provider, for example `5.0`. A Pulumi plugin has none, so a request
  that gives them is refused.
- **Manifest**: a JSON file that lists the protocol versions of a provider. A
  Pulumi plugin has none, so a request that names one is refused.

## What you need

- A namespace, for example `acme`.
- A personal access token. To make one, see
  [Access tokens](../guides/access-tokens.md). The publisher needs the actions `registry:manage-keys` and
  `registry:publish`. Each person or job that installs the plugin needs a token
  with `registry:read`. A token with `registry:manage`
  deprecates, yanks or revokes a version. The role `admin` holds all four
  registry actions.
- An OpenPGP signing key pair. To make one, see the
  [GnuPG manual](https://www.gnupg.org/documentation/manuals/gnupg/OpenPGP-Key-Management.html).
  The build tool of the plugin signs with the private key. The namespace
  trusts only the public key (step 1).
- A plugin that your build tool packed as an archive set: one `.tar.gz` archive
  for each platform, the checksums file and the detached signature of the
  checksums file. The names are:

  ```text
  pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz
  pulumi-resource-<name>-v<version>_SHA256SUMS
  pulumi-resource-<name>-v<version>_SHA256SUMS.sig
  ```

## What the registry accepts

- **Plugins**: a Pulumi resource plugin, with the archive name
  `pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz`. The name of the
  plugin uses lowercase letters, digits and single dashes. It does not start or
  end with a dash, and it has at most 64 characters. A plugin release has no
  protocol versions and no manifest file.
- **Platforms**: the registry has no fixed list. `<os>` and `<arch>` each use
  lowercase letters and digits, 1 to 32 characters, for example `linux`,
  `darwin`, `windows`, `amd64` and `arm64`. A release has 1 to 64 archives, and
  each platform appears one time.
- **Signature**: an ASCII armored detached signature, made by a key of the
  namespace, of the exact bytes of the checksums file.

## Step 1: register the public signing key

The namespace trusts only the keys that you register. A namespace uses one set
of keys for providers and plugins. Export the public key in ASCII armor, and
send it:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -d "{\"armoredPublicKey\": $(jq -Rs . < release-key.asc)}" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/keys
```

## Step 2: publish a version

Publish has two parts. First, upload each file of the set: each archive, the
checksums file and then the signature file. Send one command for each file.
The server keeps the file and does not yet show it to a reader.

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0-darwin-arm64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0_SHA256SUMS \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

printf 'Authorization: token %s\n' "$TOKEN" | curl -X POST -H @- \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0_SHA256SUMS.sig \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

The answer to each upload command has the status 201. It holds the upload
token of that file, the SHA-256 of the bytes that the server got and their
size in bytes:

```json
{"upload": "<token>", "sha256": "<SHA-256 of the file>", "size": 1048576}
```

The field is `upload`. Keep the value of each file: the publish request below
names it. A request with an upload token that the server does not know gets
404 with the code `registry.not-staged`. Upload the file again. The server
deletes an uploaded file after 24 hours when no publish used it.

The example has two platforms. For a plugin with one platform, send only the
first archive command, and remove the second archive entry from the publish
request below. For more platforms, send the same command for each
archive.

Second, name the files in one request. The `role` of each entry is `sums`,
`signature` or `archive`. Put the upload token of the file in `upload`. Put every archive of the release in the `files`
array, one entry for each platform. The checksums file has one line for each
archive, and the server refuses a line that has no archive. Send an `Idempotency-Key` header, so that a retry after a
timeout is safe:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -X PUT -H @- \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{
    "files": [
      {"role": "sums", "name": "pulumi-resource-payments-v1.0.0_SHA256SUMS", "upload": "<token>"},
      {"role": "signature", "name": "pulumi-resource-payments-v1.0.0_SHA256SUMS.sig", "upload": "<token>"},
      {"role": "archive", "name": "pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz", "upload": "<token>"},
      {"role": "archive", "name": "pulumi-resource-payments-v1.0.0-darwin-arm64.tar.gz", "upload": "<token>"}
    ]
  }' \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/plugins/payments/versions/1.0.0
```

The server refuses the publish at the first check that fails:

1. Each archive is one gzip stream of a tar archive, with no byte after the
   end of that stream. The archive is in the unpack limits of
   [Limits](#limits).
2. The signature is valid for the exact bytes of the checksums file, and a key
   of the namespace made it. The server checks the signature before it reads
   one line of the checksums file.
3. The SHA-256 that the server computed for each archive is the SHA-256 in the
   checksums file.
4. The name of each archive gives the plugin name, the version and a platform.
   They must match the request.

A refused publish stores no release and writes an audit entry with the reason.
A published version never changes. Publish other files for the same version and
the server answers 409. Fix a mistake with a new version.

### Read a refusal

The answer to a refused publish has a 4xx status and a JSON body with three
fields: `message` names the file or the field that fails, `code` repeats the
status, and `errorCode` is the stable name of the reason. The text holds no byte
of a key. This body is the answer when a key that the namespace does not trust
made the signature:

```json
{"message":"signature key is not trusted: pulumi-resource-payments-v1.0.0_SHA256SUMS.sig","code":422,"errorCode":"registry.signature-untrusted-key"}
```

Read `errorCode` first, then the file in `message`. These are the codes of a
plugin publish:

| Status | `errorCode` | What to do |
| --- | --- | --- |
| 400 | `registry.invalid` | A field is not valid, for example a file name that is not in the list of names above, or a manifest file. Use the name in `message`. |
| 400 | `registry.bad-archive` | An archive is not one gzip stream of a tar archive, or it breaks a limit. Pack the archive again. |
| 404 | `registry.not-staged` | The upload token is not known. Upload the file again. |
| 409 | `registry.version-exists` | The version exists with other files. Publish a new version. |
| 422 | `registry.no-keys` | The namespace trusts no key. Do step 1. |
| 422 | `registry.signature-invalid` | The signature does not match the checksums file, or it is not in ASCII armor. Sign the exact checksums file again. |
| 422 | `registry.signature-untrusted-key` | No key of the namespace made the signature. Register the public key (step 1). |
| 422 | `registry.archive-set-refused` | The checksums file, a hash or a file name fails a check. Read the name in `message`. |
| 413 | `registry.too-large` | A file is above its limit. See [Limits](#limits). |
| 503 | `registry.publish-busy` | The server cannot store the files now. The staged files stay. Send the same publish again after the time in `Retry-After`. |

The full list is in the [registry API reference](../reference/registry-api.md#errors).

## Step 3: download the plugin

Download the archive of your platform from the plugin route of the namespace:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -H @- \
  -o pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/plugins/pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz
```

The server sends the archive only when the caller holds `registry:read` in the
namespace. A caller with no token gets 401. A caller with no read access, or a
URL of another namespace, gets 404.

## Install with the Pulumi CLI

Log in to OpenDustpan with a token that holds `registry:read` in the namespace,
then install the plugin with the `<namespace>/<name>` form:

```text
pulumi login https://dustpan.example.com
pulumi plugin install resource acme/payments 1.0.0
```

The CLI asks the registry lookup of the backend,
`GET /api/registry/packages/private/acme/payments/versions/1.0.0`, with the
access token of the login. The answer holds a signed download URL. The CLI
adds the archive name of its platform to the URL and downloads the archive
with no credential. `latest` in place of the version selects the highest
version that is not retracted or revoked. An exact version that is retracted
still installs, so a pinned install keeps working. A revoked version never
installs.

The end-to-end suite proves this path with the Pulumi CLI 3.250.0 and later.
The Pulumi CLI 3.200.0 does not ask the backend and fails with "package
acme/payments@1.0.0 not found".

Notes:

1. Use the `<namespace>/<name>` form. The form `private/acme/payments` does
   the same. A bare name such as `payments` works only when one namespace that
   you can read holds a plugin of that name: with two, the CLI reports the name
   as ambiguous and installs nothing. A bare name can also install a public
   plugin with no request to the server, for example `random`.
2. Run `pulumi plugin install` before `pulumi up` on a new machine or a CI
   runner. `pulumi up` installs a missing plugin from the download URL of the
   SDK of the plugin, not through the registry lookup.
3. Do not use `--server`. With it, the CLI does not ask the registry lookup,
   and it sends no token, so the download fails.
4. The Pulumi CLI prints the signed URL in the text of a failed download and
   at `-v=1`. The URL is valid for 300 seconds, and a server accepts 60
   seconds more for the clocks of two servers. It downloads one version of one
   plugin only. Its payload names the namespace, the plugin, the version and
   the principal that asked for it. It holds no secret.
5. The server signs the URL with a key of the session key ring (see
   [Session keys](../guides/session-keys.md)). A new session key version does
   not end a URL. A rotation that retires every version, and a restore of a
   backup, end each URL within 1 minute. They end the console sessions of
   those versions too.
6. A revoke of the access token does not end a URL that the token already got.
   The URL works for at most 360 seconds after the server made it. To stop it
   before that, revoke the grant that gives `registry:read`, or disable the
   principal. The bootstrap administrator has no grant and no principal record.
   To stop its URL, [end each signed URL](../guides/session-keys.md#end-each-session-and-each-signed-url)
   with `retireAll`. Each instance refuses the URL within 60 seconds. This also
   ends each console session. A download that already runs continues.
7. The server checks the IP allowlist of an access token when the token asks
   for the URL, not at the download. A URL from a token that is limited to one
   network also works from another network until the URL expires. The
   installation list and the namespace list still apply to the download.

At the download, the server checks again that the principal who asked for the
URL holds `registry:read` in the namespace, that nobody deleted or disabled
this principal, that the version is not revoked, and the SHA-256 of the stored
archive. A new principal with the same subject cannot use a URL of the deleted
principal. The answer has the header
`X-Dustpan-Archive-SHA256` with the SHA-256 that the server checked. The
download of step 3 has the same header.

The audit log says who got a URL, why and what it downloaded. The entry of the
lookup and each entry of a download with a valid URL hold these changes, so
the same `registry.urlIssuance` value joins them. No entry holds the URL.

| Change | Value |
| --- | --- |
| `registry.urlIssuance` | The ID of this URL. |
| `registry.urlKeyId` | The session key version that signed the URL. |
| `registry.urlExpiresAt` | The end of the 300 seconds. |
| `registry.readGrants` | The IDs of the grants that give the principal `registry:read` in the namespace at that time. `administrator` for an administrator token, which needs no grant. `none` when no stored grant gives it. A download that the server refuses before or at the access check has no such change. |

The Pulumi CLI shows only the status of a refused download, not its text:

| Status | Cause | What to do |
| --- | --- | --- |
| 404 from the lookup ("package acme/payments@1.0.0 not found") | The token has no `registry:read` in `acme`, or the namespace, the plugin or the version does not exist, or the version is revoked. | List the versions with `GET /api/dustpan/v1/namespaces/acme/registry/releases`. |
| 403 at the download | The URL expired, changed, or names a retired session key version. | Run `pulumi plugin install resource acme/payments 1.0.0` again. |
| 404 at the download | The principal that asked for the URL lost `registry:read`, or was deleted, made again or disabled, or was a temporary administrator that ended, or the platform has no archive. | Run the command again. If it fails again, ask an administrator for the grant, or publish the archive of the platform. |
| 409 at the download | The version was revoked after the lookup. | Install another version. |
| 500 | The server cannot read a record that it needs to decide, for example the principal or its grants, at the lookup or at the download. It sends no URL and no archive, and the audit log names the cause. | Read the server log and run the command again. |
| 503 | The server cannot sign or check a URL now, or it sends the largest number of downloads. | Run the command again after the `Retry-After` time. |

## Install without the registry lookup

An older Pulumi CLI does not ask the registry lookup. Use one of these two ways
with it. They also work with a new one. Both use the download of step 3, which
needs the access token, and give the checked file to
`pulumi plugin install --file`.

### With the opendustpan command

```bash
opendustpan registry plugin install --server https://dustpan.example.com acme/payments 1.0.0
```

The command reads the access token from `DUSTPAN_ADMIN_TOKEN`, or from the file
in `DUSTPAN_ADMIN_TOKEN_FILE`. The token needs only `registry:read` in the
namespace. The flags come before the plugin:

| Flag | Default | Use |
| --- | --- | --- |
| `--server` | `DUSTPAN_SERVER` | The base URL of the server. |
| `--ca-file` | none | A PEM bundle of CA certificates for the server. |
| `--os`, `--arch` | the platform of this machine | The platform of the archive, for example `linux` and `amd64`. |
| `--pulumi` | `pulumi` | The Pulumi CLI to run. |

The command does these steps:

1. It finds the Pulumi CLI. A name without `/` comes from `PATH`. The command
   refuses a program that `PATH` finds in the current directory or at a
   relative path, because a project that you downloaded can hold a file named
   `pulumi`. A value with `/` is your choice: a relative path starts at the
   current directory.
2. It downloads the archive, at most 512 MiB, and compares its SHA-256 with the
   header `X-Dustpan-Archive-SHA256`. When they are different, or the header is
   missing, it runs nothing and exits with code 1.
3. It prints the SHA-256 and the full path of the Pulumi CLI, and runs
   `pulumi plugin install resource payments 1.0.0 --file <archive>`. It exits
   with the exit code of the Pulumi CLI.

The checksum proves only that the bytes are the bytes that the server sent. The
command does not check the OpenPGP signature of the release: the server checks
it when you publish.

The Pulumi CLI gets only these variables, when they have a value:

| Variable | Use |
| --- | --- |
| `PATH`, `HOME`, `TMPDIR` | The programs, the home directory and the temporary directory. |
| `PULUMI_HOME` | The Pulumi CLI installs the plugin in `plugins` in this directory. Without the variable, it installs the plugin in `.pulumi/plugins` in the home directory of your user account, also when `HOME` names another directory. |
| `PULUMI_SKIP_UPDATE_CHECK` | The command sets it to `true`. |

It does not get the proxy variables such as `HTTPS_PROXY`, because the install of
a file sends no request through a proxy and the address of a proxy can hold a
password. The download of the command itself uses them. A proxy address with a
wrong `%` code, for example in its password, is ignored: the download then
connects with no proxy. The Pulumi CLI does not get `PULUMI_ACCESS_TOKEN` or a
variable of OpenDustpan.

When the value of a variable of the table holds an access token of the command,
the command names the variable and stops before the download. This check does
not find an encoded token, for example one with `%` codes.

`plugins` in the directory of `PULUMI_HOME` can be a link to another directory.

Limits of the command:

- The Pulumi CLI runs as your user. It can read what your user can read, for
  example the file in `DUSTPAN_ADMIN_TOKEN_FILE` and the logins in the Pulumi
  home. On Linux it can also read the environment of the `opendustpan` process.
  Name only a Pulumi CLI that you trust.
- Another process of your user can change the archive between the check and the
  install: on Linux through `/proc`, on macOS through the file in the temporary
  directory. Another user cannot.
- The command deletes the archive at the end. When you cancel it, it
  interrupts the Pulumi CLI, waits at most 10 seconds, kills it if it still
  runs, and deletes the archive. The kill does not reach the programs that a
  wrapper script in `--pulumi` started.
- An interrupted Pulumi CLI can leave a part of the plugin and a `.partial` file
  in its `plugins` directory. Run the command again to repair the plugin.
- When the terminal closes or the process is killed, a directory
  `opendustpan-plugin-*` can stay in the temporary directory. Delete it.

### With curl

```bash
name=pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz
curl --fail -H "Authorization: token $TOKEN" -D headers.txt -o "$name" \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/plugins/$name"
sum=$(tr -d '\r' < headers.txt | awk 'tolower($1) == "x-dustpan-archive-sha256:" { print $2 }')
echo "$sum  $name" | sha256sum -c && pulumi plugin install resource payments 1.0.0 --file "$name"
```

On macOS, use `shasum -a 256 -c` in place of `sha256sum -c`. When the check
fails, the last command does not run. Delete the file and download it again.

## What the registry refuses at download

- A stored archive that fails its SHA-256 check: 403. The server sends no
  archive byte and writes an audit entry. The text is "stored archive fails its
  checksum: plugin {name} version {version} for {os}-{arch}: publish a new
  version of the plugin with PUT
  `/api/dustpan/v1/namespaces/acme/registry/plugins/{name}/versions/<new version>`",
  with the plugin, the version, the OS and the architecture of the request in
  place of `{name}`, `{version}`, `{os}` and `{arch}`. Publish the new version
  as in step 2. A repeat publish of the same version does not replace the
  stored archive.
- A stored archive whose file is missing: 500 with the code `server.internal`.
  The server sends no archive byte and writes an audit entry. The log of the
  server holds the text "the stored archive is missing: publish a new version
  of the plugin with PUT `/registry/plugins/{name}/versions/{version}`". Publish
  the new version as in step 2. A repeat publish of the same version does not
  restore the file.
- An unknown plugin, version, OS or architecture: 404 that names them.
- A download when the server already sends the largest number of plugin and
  provider downloads at the same time: 503 with the code
  `registry.spools-busy` and a `Retry-After` header. The server opens no
  stored file, reads no byte of it and writes an audit entry. Send the download again after the `Retry-After` time. The operator
  sets the number with `--max-plugin-spools`. A principal that already holds
  its share of downloads (`--max-plugin-spools-per-principal`) gets the same
  answer, and the other principals keep the free slots.

## Limits

| Limit | Value |
| --- | --- |
| One archive | 512 MiB |
| One file in an archive when unpacked | 16 MiB |
| One archive when unpacked | 64 MiB |
| Entries in one archive | 1,024 |
| Unpacked size of an archive, as a multiple of its compressed size | 100 |
| Gzip streams in one archive | 1 |
| Plugin and provider downloads at the same time, for the server | 8, set by `--max-plugin-spools` (`DUSTPAN_MAX_PLUGIN_SPOOLS`) |
| Plugin downloads at the same time, for one principal | 2, set by `--max-plugin-spools-per-principal` (`DUSTPAN_MAX_PLUGIN_SPOOLS_PER_PRINCIPAL`) |

The server keeps each download in a temporary file of up to 512 MiB until the
send ends. The bound of plugin and provider downloads at the same time limits
the disk space of these files. `0` gives the default of 8. The server does not start with a
negative value.
