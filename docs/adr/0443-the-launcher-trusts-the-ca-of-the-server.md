# 443. The launcher trusts a CA of the server that the operator names

Status: accepted · 2026-12-23. Records decisions of the lead of 23 December 2026.

Changes:

- Extends ADR 134 decision 3: the command line of `run` gets the optional flag `--server-ca-file`.

## Context

A server can have a certificate of a private CA. The launcher accepts only the
roots of its image. So a team with a private CA must build its own launcher
image before the first job, and must build it again when the CA changes. The
flag `--ca-file` is not for this. It names the CA of the coordinator (ADR 134
decision 3).

ADR 330 decision 6 gives the tool steps a bundle with the CA of the job proxy.
No decision says that this bundle has the CA of the server.

## Decision

An item with the tag "(lead)" is a decision of the lead of 23 December 2026.

1. **The flag (lead).** `dustpan-launcher run --server-ca-file <file>` names a
   PEM file with one or more CA certificates. The flag is optional, for each
   handoff. Without it, the launcher works as before.
2. **What it changes (lead).** The launcher accepts a certificate of the server
   that chains to a root of the image or to a CA of the file. It uses the CA of the
   file only for the connection to the host and the port of `--server`. A
   connection to a proxy, to the coordinator or to another host uses the roots
   that it uses today.
3. **No skip (lead).** No flag, variable or setting turns the check of a certificate
   off. The checks of the name, the time and the TLS version do not change.
4. **The checks at the start (lead).** The launcher opens and reads the file one time, before the
   session exchange and before the first step. It follows a symbolic link, because Kubernetes
   mounts a ConfigMap and a Secret through links. Each check is on the opened file and not on
   the link. The launcher refuses a file that is not a
   regular file or is above 64 KiB. It refuses more than 64 certificates, a certificate that is
   not a CA, and a subject that the server does not accept (decision 6). It refuses a block other
   than `CERTIFICATE`, and all other text before, between and after the blocks. Only a line that is
   empty or starts with `#` can be there, because the usual CA bundles name each certificate in such a
   line. A `#` line with a PEM marker is refused. So a damaged block is an error and is never left out. A file with a
   private key gets its own error text, which does not show the content. A refused
   file ends the launcher with the exit code 64. It never continues with only
   the roots of the image.
5. **A step cannot change it (lead).** The launcher keeps the certificates in memory. It
   refuses a file in the work directory or the secrets directory. It also refuses
   a file that the group or other users can write. It refuses a file that the user of the steps
   owns, except when the file is on a mount that is read only. The user of the steps is the step
   user, or the user of the launcher when there is no step user. So a step cannot change the
   file for the next job. The runner and the coordinator give a step no other path to the file. Each of these checks covers the target of
   a link too: a link to a file in the work directory is refused.
6. **The operator can see it (lead).** The log of the launcher names the subject, the end
   date and the SHA-256 of each added CA, before the session exchange. The launcher sends the same values in
   the session exchange, and the job in the API shows them.
7. **The runner gives the file (lead).** A runner that joined with a CA file gives
   that file to the launcher. The Kubernetes coordinator gets the same later, from a
   ConfigMap or a Secret that the operator names.

## Not decided here

- **The CA in the bundle of the steps.** The tool in a step also connects to the
  server, for example OpenTofu for the state. A CA in the bundle of a step counts for
  each connection of the step, also to a cloud provider. The project owner decides
  if the launcher adds the CA of the server to it. Until then, a team adds
  its CA to its own image of the steps, and the guide says how.

## Consequences

- The launcher of the project works with a server of a private CA. The tool
  steps still need the CA in their image.
- A person who can change the file or the flag can name another CA. This person can
  already change `--server`, so the file gives no new right.
- A CA that ends stops the launcher at the session exchange. The log of the launcher and
  the earlier jobs in the API have the end date.
- A launcher with no step user needs a file of another user or a read-only mount. This is so for a
  launcher that runs as root, and for the isolation `process`, where the runner has the same user.
  Kubernetes mounts a ConfigMap and a Secret read only.
- A CA bundle with other text between the certificates is refused, for example the output of `openssl
  x509 -text`. The guide gives the command that removes the text.
- The certificate of `opendustpan dev` is not a CA, so the flag refuses it.

## Alternatives

- **Trust the certificate of the first connection.** An attacker on the network at that
  moment then keeps the trust.
- **`SSL_CERT_FILE` for the launcher.** It replaces the roots of the image and counts for each
  connection of the process. A mistake in the file has no error.
- **The CA from the server through the runner.** The runner gets it over a connection that needs
  the CA first.
