---
rfc: 163
title: An automatic apply after a restore
status: draft
created: 2026-12-23
---

# RFC 163. An automatic apply after a restore

Status: draft.

## Problem

A restore gives each stack and each workspace the state of the backup. The real resources do not go
back. A resource that somebody created after the backup exists, but the restored state does not name it.
The next plan then shows it as a resource to create.

- When a person reads this plan, the person can see the mistake.
- When nobody reads it, the apply creates the resource a second time. Or the apply fails, because the
  name is in use.
- A resource that somebody replaced after the backup is in the state with its old ID. The apply can then
  create it again.
- Somebody deleted a resource and its code after the backup. An apply from the older code can create it
  again.

### What can apply with nobody reading the plan

| Source | On `main` today | Decided, not built |
| --- | --- | --- |
| A pipeline that runs `pulumi up --yes` or `tofu apply -auto-approve` with an access token | Yes | - |
| A schedule or a `follows` trigger | No. A trigger starts a plan only (ADR 267) | An ownership rule can give the result `auto` for a kind of source (ADR 410). A scheduled apply still waits at a built-in gate that an administrator can switch off (ADR 258 decision 3) |
| A drift result | No. A drift check only plans | An opt-in setting starts a remediation job (ADR 358) |
| An event of a Git host | No. The server connects no planner to these events | A preview rule applies to its own forks (ADR 407 decision 6), and a review unit applies on each push (ADR 413 decision 7) |
| A job that a program starts through the API | No. The server starts plan jobs only | The same gates as for each job (ADR 258 decision 4) |

So the server itself applies nothing after a restore today. The question is open for the day when it
starts apply jobs. The pipelines are a danger today.

### What the server knows

- The swap step of a restore records its end. The namespaces and their units are known at that time.
- The backup before the restore holds the newer state of each unit. The swap can compare the number of
  the newest state version of each unit on both sides. A restore into an empty installation has no such
  side.
- No field of a unit says today that a restore changed its state.

## Options

### Option A. Information only

The release stays as it is. The guide tells the operator to stop the runners and the pipelines before the
restore, to check each plan, and to start them again.

- Gives: no new code, and no installation stops.
- Costs: one forgotten schedule is enough. An operator who restores after a disaster reads the guide in a
  hurry.

### Option B. An automatic apply waits for a person

After a restore, each unit whose state can be older than its resources gets a **restore hold**. The hold
is a stored record with the restore, the unit and the time.

1. While a unit has the hold, an apply of a job of this unit waits for the approval of a person, also when
   each gate allows it. This includes a destroy and a refresh that writes. `autoApply` is `false`. The
   decision record names the hold and the restore. The plan phase runs.
2. The approval is for the stored plan of the job, as for each approval. A person who can approve a job of
   the unit can give it. The person who started the job cannot be the only one, when the rules of the unit
   say so.
3. The hold of a unit ends with the first successful apply after an approval, or when a person ends it. Each
   end writes an audit entry.
4. The result of the restore gives the count of the units with the hold. The API lists them.
5. No setting turns the hold off before a restore. A setting would be on by habit in the installation that
   needs the hold.

- Gives: nobody creates a resource a second time with a job that no person saw. It needs no knowledge of
  the operator.
- Costs:
  - An unattended installation stops to apply until a person acts. After a restore at night, no schedule
    applies before the morning.
  - An installation with 500 units has up to 500 holds. Without one act for many units (question 3), a
    person repeats the same step.
  - A preview or a review unit waits too, although a double resource is cheap there.
  - One more reason for "waiting for approval", which the console and the CLI must show.
  - The hold does not stop a pipeline that runs the CLI. The server cannot see if a person watches that
    CLI (question 4).

### Option C. No automatic plan either

A trigger starts nothing for a unit with the hold.

- Gives: fewer jobs right after the restore.
- Costs: the plan is what shows the person the difference. Option C takes it away, and it protects no
  resource that option B leaves open.

## Proposal

Option B, together with the guide of option A. The hold belongs in the same release as the first apply job
that no person approves. Before that release it would hold nothing.

Option B adds a rule to ADR 267 decision 3, ADR 358 decision 6, ADR 407 decision 6 and ADR 413 decision 7.
It takes nothing away from them, because each of them keeps the gates. For previews and review units it is
a new wait, and the owner must accept it.

## Open questions

The answers have one word. The recommendation is the first answer of each row.

| Question | Answers | What follows |
| --- | --- | --- |
| 1. Does an automatic apply wait for a person after a restore? | yes, no | **Yes:** no job applies on a restored state before a person saw one plan. Unattended installations stop until a person acts. **No:** option A. A schedule can create resources a second time |
| 2. Which units get the hold? | changed, all | **Changed:** only a unit whose newest state version differs between the backup and the data before the restore. In an empty installation, all units. A small mistake in this comparison leaves a unit open. A unit whose resources changed with no state write is not found, but the restore did not cause that. **All:** simpler and safer, and a restore of a backup from one hour ago holds each unit |
| 3. Can one act end the hold of many units? | yes, no | **Yes:** a person ends the holds of all units of one namespace with one request, with a reason. The server checks the right to approve for each unit, and names the units that it skipped. The person can do this without reading a plan. **No:** one act for each unit |
| 4. Does the hold also stop a CLI that writes state with an access token? | no, yes | **No:** the guide tells the operator to stop the pipelines. An apply by a person at a terminal works. **Yes:** the server refuses the start of an update or the lock of a workspace until a person ends the hold. This also protects against the danger of today, but it stops the person who repairs the installation with the CLI. The two CLIs show the text of the refusal in different ways |
| 5. Do previews and review units get the hold? | yes, no | **Yes:** one rule, with no exception to explain. **No:** they apply again at once, and can leave a second set of test resources that costs money |

Question 4 is the only one that changes something for the release of today. It can have its own answer
before the others.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The swap writes the holds in the primary installation, and each end of a hold is a write under the fence of its namespace.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
