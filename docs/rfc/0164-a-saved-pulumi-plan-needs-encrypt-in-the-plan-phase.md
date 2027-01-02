---
rfc: 164
title: A saved Pulumi plan needs encrypt in the plan phase
status: discussing
created: 2027-01-02
---

# RFC 164. A saved Pulumi plan needs encrypt in the plan phase

Status: discussing.

## Problem

ADR 437 decision 1 (owner) says that the plan phase of a Pulumi apply runs
`pulumi preview --save-plan`. ADR 462 decision 2 (owner) gives the action
`unit:encrypt` to the apply phase only. The two decisions cannot both hold for
a stack whose plan holds a secret value.

We tested this on 2 January 2027 with the Pulumi CLI 3.262.0, the server binary
over TLS and the job token of a plan phase. The program had one secret config
value and one output that the program marks as secret.

| Step | Result |
| --- | --- |
| `pulumi preview --json --save-plan=<file>` with the job token of the plan phase | Exit code 3. The preview document is complete on the standard output. The plan file is empty. The error is `failed to encrypt secret value: [403] job token may not do the action unit:encrypt before the apply phase of the job`. The server log shows three `POST /api/stacks/{namespace}/{project}/{stack}/encrypt` with 403. |
| The same command with the job token of an apply phase | Exit code 0. The plan file holds each secret value as a ciphertext of the stack. |
| `pulumi up --plan=<file>` with the job token of the apply phase | Exit code 0. The outputs show `[secret]`. |
| The same two commands for a program with no secret value, plan phase then apply phase | Both succeed. The CLI sends no `encrypt` request. |

So the CLI seals each secret value of the saved plan with the key of the
stack, and it asks the server to do this. ADR 213 decision 2 expected the case:
"If the preview needs `unit:encrypt`, this decision changes before the code
lands." ADR 462 came later and kept the refusal, with the reason "The Pulumi
CLI encrypts the secrets that it writes."

Without a decision, an apply job of a stack whose plan holds a secret value
fails in its plan phase. Most stacks in production have such a value.

## Options

1. **Do nothing.** A Pulumi apply on a runner works only for a stack whose plan
   holds no secret value. The plan phase of each other stack fails closed, and
   the job log shows the error of the CLI. No secret leaves the server. The
   exit test of milestone 5 cannot run a program with a secret through an
   apply job.
2. **Allow `unit:encrypt` in the plan phase of a job that can apply, on two
   routes.** The job token of a plan phase gets `unit:encrypt` when all of
   these are true:
   - the unit is a stack;
   - the operation of the job is `apply`, so the job has an apply phase. A job
     that only plans saves no plan and gets no encrypt;
   - the conditions of ADR 213 decision 2 for `unit:decrypt` hold for the job
     (the starter has `unit:read-secrets`, or the commit is the head of a
     protected branch);
   - the starter holds `unit:encrypt`, as ADR 462 decision 1 asks for each
     action;
   - the route is `encrypt` or `batch-encrypt` of the stack of the job.

   What the code of a plan gets: a ciphertext, under the key of the stack, of a
   text that the code chose. It gets no plain text that it did not have. A
   plan that passes these conditions can decrypt already, which is the stronger
   action. The ciphertext changes nothing on the server: the plan phase still
   has no state write and no checkpoint. A person could later put such a
   ciphertext in a config file of the stack, but the same person can put the
   plain text there.
3. **Run the preview a second time in the apply phase.** The plan phase runs a
   preview with no saved plan. After the approval, the apply phase runs
   `preview --save-plan` and then `up --plan`. This needs no encrypt in the
   plan phase. It breaks ADR 437 decision 1: the approver would approve a
   preview, and the CLI would enforce another plan that no person saw. The
   server would have to compare the two, and no reader of the saved plan
   exists for that.
4. **Seal the plan in the launcher.** The CLI has no flag for a second key for
   the saved plan: the plan uses the secrets provider of the stack. A stack
   with a passphrase provider encrypts on the runner already and needs no
   server call. We cannot change the provider of a stack for one step.

## Proposal

Option 2. It keeps ADR 437 decision 1 whole, it gives the plan phase nothing
that reads or writes the unit, and it names the routes.

The changes to the decisions would be:

- ADR 462 decision 2: the row `unit:encrypt` gets "only for the saved plan of
  a stack, in a job that can apply, under the conditions of ADR 213 decision
  2" in the column Plan.
- ADR 213 decision 2: the sentence "It gets no state write, no checkpoint and
  no `unit:encrypt`" gets the same exception.

## Open questions

- Does the owner accept option 2? The project owner decides.
- Must the server limit the number or the size of the values that a plan phase
  encrypts? The encrypt routes have their limits for each request today. The
  owner or the lead decides.
- Must each encrypt of a plan phase write an audit entry? Today an encrypt of
  an apply phase writes what the route writes for each caller. The lead
  decides.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The change adds no write.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
