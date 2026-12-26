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
2. **Log of the launcher.** Before the session exchange, it names the subject, the end date and the SHA-256 of each added CA.
3. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` shows the same values.
4. **Docs page.** `docs/reference/launcher.md` has the flag, and `docs/guides/runners.md` says how to
   add the CA to the image of the steps.

| Error | What the person reads |
| --- | --- |
| The file has a private key | `--server-ca-file: the file has a private key. Give a file with certificates only.` |
| A step could change the file | `--server-ca-file: the user of the steps owns the file. Mount it read only, or give a file of another user.` |
| The file is not valid | `--server-ca-file: <reason>`, for example `the file is above 64 KiB` |

## What Changes

- The launcher gets the optional flag `--server-ca-file`.
- It checks the file at the start, and it uses the CAs only for its connection to the server.
- The session exchange and the job document name the added CAs.

Out of scope:

- The bundle of the tool steps. ADR 443 leaves it open.
- The flag of the runner at its join. Step 1 of the user path needs it. The session that builds the join of the
  machine runner adds it to its own change. Until then, only a person who starts the launcher can use the flag.
- The Kubernetes coordinator: #6130.

## ADR check

- ADR 443 decisions 1 to 7 (lead). This change builds decisions 1 to 6.
- ADR 134 decision 3 (untagged): "A flag that is unknown, twice or without a value ends the launcher
  with the exit code 64. No flag carries a credential." Changed by: ADR 443 extends decision 3. It
  agrees: the file has certificates only. Other links in the chain: ADR 199, 330, 414, 416 and 439. None
  changes the flags.
- ADR 133 decision 11 (changed by ADR 439) and the session exchange: the request gets one optional
  field. Changed by: ADR 204, 350, 386 and 439. None sets the fields of the request. It agrees.
- ADR 330 decision 6 (owner): "It writes a bundle (the roots of the image plus the CA) for the tool steps".
  "The CA" is the one of the job proxy. Changed by: ADR 353 and ADR 430, for other decisions. The bundle does not
  change.
- ADR 250 decision 1 (owner): "Every security-relevant path has at least two independent layers. Each layer
  must stop the attack alone, without help from the others." Changed by: ADR 382 (the denial limiter,
  which this change uses) and ADR 396 (a refusal before each request has no audit entry; the same holds for the
  start of the launcher). It agrees: see "Layers" in the design.

Conflict with an owner-tagged ADR: none.

## Open questions

none

The question about the bundle of the steps is with the project owner. This change does not depend on
the answer.
