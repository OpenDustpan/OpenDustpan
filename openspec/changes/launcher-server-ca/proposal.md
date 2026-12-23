# Trust a CA of the server in the launcher

Issue: #6128.

## Why

**Persona: runner operator.** An operator runs a server with a certificate of a private CA. The
launcher accepts only the roots of its image. So each job fails at the session exchange, until
the operator builds an image of the launcher with that CA. The operator must do this again when the CA
changes.

The user path:

1. **Command line.** The operator gives the CA file to the runner at its join. The runner starts
   the launcher with `--server-ca-file <file>`.
2. **Job log.** It names the subject, the end date and the SHA-256 of each added CA.
3. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` shows the same values.
4. **Docs page.** `docs/reference/launcher.md` has the flag, and `docs/guides/runners.md` says how to
   add the CA to the image of the steps.

| Error | What the person reads |
| --- | --- |
| The file has a private key | `--server-ca-file: the file has a private key. Give a file with certificates only.` |
| The file is not valid | `--server-ca-file: <reason>`, for example `the file is above 64 KiB` |

## What Changes

- The launcher gets the optional flag `--server-ca-file`.
- It checks the file at the start, and it uses the CAs only for its connection to the server.
- The session exchange and the job document name the added CAs.

Out of scope:

- The bundle of the tool steps. ADR 443 leaves it open.
- The flag of the runner at its join. The change of the machine runner has it.
- The Kubernetes coordinator: #6130.

## ADR check

- ADR 443 decisions 1 to 7 (lead). This change builds decisions 1 to 6.
- ADR 134 decision 3 (untagged): "A flag that is unknown, twice or without a value ends the launcher
  with the exit code 64. No flag carries a credential." Changed by: ADR 443 extends decision 3. It
  agrees: the file has certificates only.
- ADR 330 decision 6 (owner): the bundle of the tool steps has the roots of the image and the CA of the job proxy. It does
  not change.
- ADR 250 (owner, defense in depth): see "Layers" in the design.

Conflict with an owner-tagged ADR: none.

## Open questions

none

The question about the bundle of the steps is with the project owner. This change does not depend on
the answer.
