# Manage registry versions

Use these commands for providers, modules and Pulumi plugins. A state
change keeps the release record and its checksums. You cannot undo it.

Set `DUSTPAN_SERVER` to the server URL. Put your personal access token in a
file that only you can read. Set `DUSTPAN_ADMIN_TOKEN_FILE` to its path.
Use `--ca-file` if your server has a private certificate authority.

## Find a release

With `registry:read` on the namespace, list releases and trusted signing keys.

```sh
opendustpan registry release list --namespace acme
opendustpan registry keys list --namespace acme
opendustpan registry release show --namespace acme --kind provider --name payments --version 1.0.0
```

The default list shows published and deprecated versions. To see retracted
and revoked versions too, run this command.

```sh
opendustpan registry release list --namespace acme --include
```

Use `--kind plugin` for a Pulumi plugin. For a module, use `--kind module`
and add the target system, for example `--system aws`. The detail shows
file checksums and the signature result at publication
(`signatureVerifiedAtPublish`). Modules have no
signature. Adding or removing a trusted key requires `registry:manage-keys`.

## Change the state

You need `registry:manage` on the namespace. Give a reason of up to 500
characters. The audit log records your identity, the release, the state
change and the reason. Keep secrets out of the reason.

Choose the action that fits the fault. The examples below show the possible
steps in order. You can skip directly to revoke.

```sh
opendustpan registry release deprecate --namespace acme --kind provider --name payments --version 1.0.0 --reason "Use 1.0.1"
opendustpan registry release revoke --namespace acme --kind provider --name payments --version 1.0.0 --reason "Unsafe archive"
```

A provider or a module version has no yank. OpenTofu reads the version list
before each download, so a pin of a version that left the list stops working.
A yank of a provider or a module answers 422 with the code
`registry.yank-unsupported` and writes one denied audit entry. Deprecate or
revoke the version instead.

A Pulumi plugin version can also be yanked:

```sh
opendustpan registry release yank --namespace acme --kind plugin --name payments --version 1.0.0 --reason "Incorrect defaults"
```

| Action | State | In the index | Direct download |
| --- | --- | --- | --- |
| Publish | published | Yes | Yes |
| Deprecate | deprecated | Yes, with a warning where supported | Yes |
| Yank (plugins only) | retracted | No | Yes |
| Revoke | revoked | No | HTTP 409 |

A retracted version can only move to revoked. A revoked version is final.
Repeating the action for the current state writes no new audit entry. A move
to an earlier state or out of revoked fails and writes one denied audit entry.
A download of a revoked version writes one denied audit entry too.

The command prints the result, for example `Revoked provider payments 1.0.0.`

A client that resolves a version through the index cannot find a retracted
or revoked version. OpenTofu resolves every version through the index, so
`tofu init` cannot install a revoked version, also for an exact pin. A client
with the archive URL of a retracted plugin can still download it until
revocation.
If a pin fails with `registry.version-revoked`, list releases and select a
different version. For a private plugin, use the
[authenticated download](registry/pulumi-plugins.md#the-pulumi-cli).
