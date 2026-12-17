# Publish and download a private Pulumi plugin

This page shows how a platform team publishes a private Pulumi resource plugin
to OpenDustpan, and how a person or a job downloads the archive with an HTTP
request. The registry holds the plugins that a team builds itself. It does not
copy them from a public source.

The Pulumi CLI `plugin install` command does not work with a private route yet.
See [The Pulumi CLI](#the-pulumi-cli).

Each version of a plugin is signed. The server checks the signature and the
SHA-256 of each archive when you publish. The server checks the SHA-256 of the
stored archive again when you download it, before it sends one byte.

The paths of the API are under `/api/dustpan/v1`.

## What you need

- A namespace, for example `acme`.
- A personal access token with the actions `registry:manage-keys` and
  `registry:publish` for the publisher, and a token with `registry:read` for
  each person or job that installs the plugin. A token with `registry:manage`
  deprecates, yanks or revokes a version. The role `admin` holds all four
  registry actions.
- A plugin that your build tool packed as an archive set: one `.tar.gz` archive
  for each platform, the checksums file and the detached signature of the
  checksums file. The names are:

  ```text
  pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz
  pulumi-resource-<name>-v<version>_SHA256SUMS
  pulumi-resource-<name>-v<version>_SHA256SUMS.sig
  ```

The name of the plugin uses lowercase letters, digits and single dashes. It
does not start or end with a dash, and it has at most 64 characters. A plugin
release has no protocol versions and no manifest file.

## Step 1: register the public signing key

The namespace trusts only the keys that you register. A namespace uses one set
of keys for providers and plugins. Export the public key in ASCII armor, and
send it:

```sh
curl -X POST -H "Authorization: token $TOKEN" \
  -d "{\"armoredPublicKey\": $(jq -Rs . < release-key.asc)}" \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/keys
```

## Step 2: publish a version

Upload each file of the set: each archive, the checksums file and the
signature file. Send one command for each file. The answer to each command
holds an upload token for that file:

```sh
curl -X POST -H "Authorization: token $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

curl -X POST -H "Authorization: token $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0-darwin-arm64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

curl -X POST -H "Authorization: token $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0_SHA256SUMS \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads

curl -X POST -H "Authorization: token $TOKEN" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @pulumi-resource-payments-v1.0.0_SHA256SUMS.sig \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/uploads
```

The example has two platforms. For a plugin with one platform, send only the
first archive command, and remove the second archive entry from the publish
request below. For more platforms, send the same command for each
archive.

Name the files in one request. Put every archive of the release in the `files`
array, one entry for each platform. The checksums file has one line for each
archive, and the server refuses a line that has no archive. Send an `Idempotency-Key` header, so that a retry after a
timeout is safe:

```sh
curl -X PUT -H "Authorization: token $TOKEN" \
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

## Step 3: download the plugin

Download the archive of your platform from the plugin route of the namespace:

```sh
curl -H "Authorization: token $TOKEN" \
  -o pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz \
  https://dustpan.example.com/api/dustpan/v1/namespaces/acme/registry/plugins/pulumi-resource-payments-v1.0.0-linux-amd64.tar.gz
```

The server sends the archive only when the caller holds `registry:read` in the
namespace. A caller with no token gets 401. A caller with no read access, or a
URL of another namespace, gets 404.

## The Pulumi CLI

The `pulumi plugin install` command does not work with a private route yet. For
a server that is not a public plugin server, the CLI sends a credential only
when the address of the server holds a user name and a password before the host
name. It never sends an access token. The plugin route reads the access token
in the `Authorization` header only, so the CLI gets 401. A later change will
add a way to install from a private route. Until then, download the archive
with the command of step 3.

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
  sets the number with `--max-plugin-spools`.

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

The server keeps each download in a temporary file of up to 512 MiB until the
send ends. The bound of plugin and provider downloads at the same time limits
the disk space of these files. `0` gives the default of 8. The server does not start with a
negative value.
