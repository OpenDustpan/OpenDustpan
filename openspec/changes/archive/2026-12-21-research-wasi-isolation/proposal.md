No issue: the owner asked for this spike directly.

Short form: a research note only. No product code, no ADR, no spec delta.

## Problem

**Persona: project owner.** Teams that run infrastructure as code on
shared infrastructure want an isolation that takes less infrastructure
work than `gvisor` (`runsc`) or `firecracker` (`/dev/kvm`). The owner asked
if a runner can run OpenTofu and the Pulumi CLI inside a WebAssembly
runtime with WASI, as a fourth isolation kind, and how slow it is. The
owner cannot decide without measurements.

## Evidence

- ADR 137 decision 2 lists three sandboxes: `firecracker`, `gvisor` and
  `process`.
- `rg -il 'wasi|wasm' docs/spikes docs/research docs/rfc docs/adr` before
  this change gives 4 files: `docs/research/licenses.md`,
  `docs/research/json-libraries.md`, `docs/rfc/0140-sqlite-driver.md` and
  `docs/adr/0415-the-sqlite-store-uses-the-ncruces-driver.md`. They are
  about the SQLite driver (a Wasm build of SQLite that `wasm2go` translates
  to Go, with no wazero) and a JSON library. None is about an isolation
  kind.
- `grep -n wazero go.mod`: no output.

## Fix boundary

Add `docs/spikes/wasi-isolation.md`: status, why, method, results with
numbers, the work for each route and a verdict. The prototype stays out of
the repository, in `/var/tmp`. The note gives the steps to reproduce each
result. No code, no ADR, no spec, no change to `go.mod`.

## Check

`make docs-lint` passes. The ASD-STE100 lint and the banned-word check
report nothing for the note.

## ADR check

- ADR 15: an open question stays in an RFC until the owner decides. This
  change adds a spike note and no ADR or RFC. Not owner-tagged.
- ADR 137 decision 2 (owner): "Three sandboxes (owner)". The note looks at
  a possible fourth kind and decides nothing. A fourth kind needs an RFC
  and a decision of the owner.
- ADR 134 decision 1 (owner): "One static binary (owner). `dustpan-launcher`
  is pure Go, with no cgo". Decision 5 (owner): "The launcher starts
  `Args[0]` with `Args[1:]`, with no shell", extended by ADR 414. The note
  says that the WASI route has no process start, so it conflicts with
  decision 5 as it stands. It changes no ADR.
- ADR 330 decision 2 and ADR 430 decision 1 (owner, tentative): "the
  sandbox runs with networking off" and "The socket carries only the proxy
  traffic". The note compares a host function to that socket and changes
  no ADR.

## Open questions

none

The questions below apply to this change only. Considered: (1) Should the
project add a `wasi` isolation kind? Open, and it stays with the owner: the
note gives the facts and does not decide. (2) Wasmtime has no measurement,
because the session refused the download of its release binary. The note
says so and compares it from its documentation. It does not block the
note. (3) The place of the text: `docs/spikes/`, in the form of
`docs/spikes/multi-instance.md`, as the owner asked.
