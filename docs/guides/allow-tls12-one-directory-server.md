# Allow TLS 1.2 for one directory server

## The risk

TLS 1.2 sends the certificate of the directory in the clear. Without ECDHE,
a person who records the connection and later gets the private key of the
directory may read the sign-in data. Update the directory to TLS 1.3 when
you can.

## Check the error

OpenDustpan requires TLS 1.3 by default. If the directory offers only TLS 1.2,
sign-in fails with HTTP 503. Check the server log for the TLS handshake error.
It names the directory address and `--tls12-destinations`.

## Add one key

Add the exact `host:port` to `--tls12-destinations` and restart OpenDustpan.
Write the host in lower case. Use the port in the URL or the default port
when the URL has none.

| Directory URL | Key |
| --- | --- |
| `ldaps://ldap.corp.example` | `ldap.corp.example:636` |
| `ldap://ldap.corp.example` with StartTLS | `ldap.corp.example:389` |

This example uses the first row. The configuration file or environment
supplies the other settings.

```sh
opendustpan serve --tls12-destinations ldap.corp.example:636
```

If the flag already has keys, add the key after a comma. Try sign-in again.
The server still checks the certificate and the address rules. The key
does not allow a connection without TLS.

## Remove the key

When the directory supports TLS 1.3, remove its key. Remove the flag if
no keys remain. Restart OpenDustpan and check sign-in again.
