# Allow TLS 1.2 for all connections

This guide shows how to let clients that offer only TLS 1.2 connect to the
listener of the server. Read the risk first.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## The risk

TLS 1.2 has no forward secrecy unless the connection uses a cipher suite with
ECDHE. If the server key is stolen later, a recorded TLS 1.2 session that does
not use ECDHE can be read. In a TLS 1.2 handshake, the server certificate is
sent before the connection is encrypted, so the certificate is visible on the
network. TLS 1.3 has neither weakness.

Allow TLS 1.2 only when a client that you cannot update must connect. Update
the client first when you can. Stop the allowance when the client is updated.

The setting covers the listener and outgoing connections of the server.
For the full list, see the [TLS reference page](../reference/tls.md).
If only one directory needs TLS 1.2, see
[Allow TLS 1.2 for one directory server](allow-tls12-one-directory-server.md).

## Start the server with the setting

Add `--allow-tls12` to the start of the server, or set the variable
`DUSTPAN_ALLOW_TLS12` to `true`. The setting takes effect at the start. A
change to a running server needs a restart.

```text
opendustpan serve --database <database> --tls-cert <cert> --tls-key <key> --allow-tls12
```

The examples use a token in `$TOKEN` and the host `dustpan.example`.

## Check the effective value

Read the settings resource of the installation. The key `tls.allowTLS12` has
the value `true` and the source `flag` (or `env` when the variable sets it).

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example/api/dustpan/v1/settings
```

The answer is `200`. Each item has the fields `key`, `value`, `source` and
`apply`. For `tls.allowTLS12`, `apply` is `restart`.

When a client that offers only TLS 1.2 connects, the connection succeeds. When
the client is not allowed, the server log holds a line that names the listener,
the client and `--allow-tls12`.

## Return to the default

Stop the server, remove `--allow-tls12` and the variable `DUSTPAN_ALLOW_TLS12`,
and start the server again. The listener then takes TLS 1.3 only.

```text
opendustpan serve --database <database> --tls-cert <cert> --tls-key <key>
```

Read the settings resource again. The key `tls.allowTLS12` has the value
`false` and the source `default`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -si -H @- \
  https://dustpan.example/api/dustpan/v1/settings
```

A client that offers only TLS 1.2 now fails to connect. The server never
retries with TLS 1.2 by itself.
