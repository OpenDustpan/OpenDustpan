---
version: 1
---

Issue: #4845.

Split from `launcher-helper-socket` (lead, 2026-12-08).

## Why

**Persona: platform engineer with a runner pool.** The engineer runs OpenTofu jobs on a self-hosted runner with a profile that has a credential file. The tool step must get the file and the helper socket, and no hook step may get them.

`launcher-helper-socket` (part 1) builds the pieces: the schema and the allowlist of `exports.files`, the writer of the credential files (`pkg/launcher/run/credfiles.go`), the helper server and its checks, the denial record and the start checks. No step calls them yet. This change connects them to the steps of a job.

Evidence (read on main at the merge base of this split):

- (read only) `pkg/launcher/run/step.go` `refuseStep` still fails a tool step whose assignment names a profile: "this launcher release cannot deliver the credentials of profile %q". This change keeps it until the server fills `Files` (Q3 of part 1).
- `git grep -n 'PathSessionCredentials' origin/main -- pkg/launcher/run` shows that no step code asks for the credentials of a step before this change.
- (read only) The gate of `launcher-namespace-sweep` part 2 (its task 0.3) waits for `launcher-step-user`. The code of `launcher-step-user` is on main (`cc76846fa`). Its tasks are not all ticked.

## What Changes

- Before each step of the role `tool`, the launcher calls the credentials route, writes the files and binds the socket, each in a child with the step credential, then starts the helper.
- The launcher adds each whole file content to the masks before the step starts.
- At the step end, the launcher closes the helper and uses the removal of `launcher-step-user`. A failed removal starts no later step.
- A hook step gets no socket, no `profile/` and no `DUSTPAN_HELPER_SOCKET`.
- The launcher adds no capability. The call of `runner.CheckLauncherCapabilities` before the first child is in part 1.

Not in this change: everything under "Not in this change" of `launcher-helper-socket`.

## Depends on

- `launcher-helper-socket` (part 1) on main.
- `launcher-namespace-sweep` part 1 and part 2 on main (task 0.2). Part 2 of the sweep waits for `launcher-step-user`.
- `launcher-step-user`.

## Usability

- A tool step finds its files and the socket with no setup. The variables name the paths.
- A hook step finds none. The guide `docs/guides/launcher-credentials.md` of part 1 says so.
- Each refusal names the value, the reason and one command.

## ADR check

The ADR check of `launcher-helper-socket` holds for this change. This change adds no decision of its own. The decisions that it implements are ADR 134 decision 7 (the helper asks the launcher over a Unix socket in the directory of the step) and decision 11 (the launcher answers only during a step of the role `tool`, and the files and the socket belong to the step user). Neither is changed here. ADR 134 carries owner-tagged decisions; this change follows them and does not change them.

## Open questions

Open questions: none. The lead answered Q1 to Q7 of `launcher-helper-socket` on 2026-12-06, and the lead approved the split on 2026-12-08.
