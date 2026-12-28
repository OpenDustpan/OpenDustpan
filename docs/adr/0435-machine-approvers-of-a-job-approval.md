# 435. A requirement names each machine that may approve a job

Status: accepted · 2026-12-19. Records decisions of the project owner of 20 November and 19 December 2026 on [RFC 134](../rfc/0134-machine-approvers-for-job-approvals.md)

Changes:

- Changes ADR 225 decision 7: a machine that the requirement names by stable ID may approve a job. The words on a person in a session hold for each other approval.
- Changes ADR 385 decision 2: an access token never fills a requirement that stores a fresh window, also with the setting off.
- Extends ADR 225 decision 6: a machine approval fills one slot, and one subject fills one slot.
- Extends ADR 227 decision 4: a requirement cannot hold both a fresh window and a machine.
- Extends ADR 362 decision 1: a requirement names a machine by the stable ID of its principal.
- Extends ADR 431 decision 2: the list, the conditions and the marks of a machine approval.

## Context

ADR 225 decision 7 says that only a person in a session approves. On
20 November 2026, the owner decided that a machine may approve a job. A
machine here is a service principal, or a person who uses an access token.
RFC 134 records that decision with its four conditions, and it asked six
questions. ADR 431 answers question 6.

The owner answered questions 1 to 5 on 19 December 2026, in comments on issue
1158. The comments are the source of each item that has the date
2026-12-19:

- [Question 1](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872069392)
  and its [addendum](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872070859):
  a token that the starter of the job created.
- [Question 2](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872158408):
  a stored fresh window with the setting off.
- [Question 3](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872217735):
  machines that fill every slot.
- [Question 4](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872235763):
  a principal or a token.
- [Question 5](https://github.com/opendustpan/opendustpan/issues/1158#issuecomment-7872392154):
  where the list is.

On question 1, the owner did not take the recommendation of the RFC. The RFC
recommended a refusal. The owner's words are: "a hard block would break
legitimate use (in a small team the admin who mints the bot tokens also starts
jobs)."

## Decision

1. **The requirement names the machine (owner, 2026-11-20 and 2026-12-19).** A
   machine fills a slot only when the requirement holds the stable ID of its
   principal in the list `machineIds`, next to users and groups. Groups never
   admit a machine. The users, the unit owners and the approve action do not
   admit one.
2. **A principal, never a token (owner, 2026-12-19).** The requirement names the
   principal. A rotated token keeps working. The audit entry names the exact
   token that approved. A team that wants separate identities creates more
   service principals.
3. **No approval of its own job (owner, 2026-11-20).** A machine never approves a
   job that it started or authored. No setting of the requirement changes this.
4. **A token that the starter created is allowed (owner, 2026-12-19).** The
   server does not refuse it. The audit entry and the decision record mark the
   approval as "approving token created by the job's starter". The server may
   also raise a notice.
5. **A stored window keeps machines out (owner, 2026-12-19).** A machine never
   fills a requirement that stores a fresh window, for each value of
   `freshAuthEnabled`. Who may approve depends only on the rule, never on a
   global switch.
   - The server refuses a save that puts a machine on a requirement with a
     window, and a save that puts a window on a requirement with a machine. The
     error names the requirement and the fix: clear the window, or give the
     machine its own requirement.
   - A stored rule can hold both, for example after a restore. The server then
     refuses the machine approval and writes the denial to the audit log. The job
     names the requirement and the window.
   - For each requirement, the API and the console list who may fill it and why.
6. **Humans only (owner, 2026-12-19).** Each requirement has a "humans only"
   toggle. When it is on, no machine approval fills the requirement, whatever the
   requirement lists.
7. **Machines may fill every slot (owner, 2026-12-19).** Requirements stay per
   approver set. A team that wants machines to approve alone names them on
   their own requirement. A team that wants a person names people or groups. The
   API and the console mark a rule that machines alone can satisfy.
8. **Limits of a machine approver are opt-in (owner, 2026-12-19).** A rule that names a
   machine can also limit it by:
   - units or namespaces
   - the kind of operation
   - changed paths, with the named path sets
   - what the plan does: resource types or addresses, no deletes, and a maximum
     number of changed resources.

   Two measures for the tokens are also opt-in: a fresh step to create a token, and short
   lifetimes. A small team never has to configure any of these.
9. **Examples, not defaults (owner, 2026-12-19).** The server has no built-in
   limits for a machine approver. The guide for approval rules gets a "best
   practices" section with example rules and the reason for each one.
10. **A shared change shows its effect (owner, 2026-12-19).** Before the switch
    `freshAuthEnabled` changes, the dialog shows how many requirements and units
    the change affects. When a global or shared setting changes how the rules or
    jobs of a team behave, the owners of the affected units get a notification.
    The notification says what changed and what it means for them.
11. **Marks (owner, 2026-11-20).** The audit entry and the decision record mark each machine
    approval.
12. **The other kinds and objects do not change (PM).** A job token, the trust
    token of a workload and an agent never approve. A change order and a profile
    draft keep ADR 225 decision 7. Each holder of `job:approve` can still reject a
    job, because a rejection only stops a change.

## Consequences

- The basic rule of decisions 1, 3 and 5 comes first. On main, any service
  principal or access token that holds `job:approve` can approve a job that is not
  a `destroy`.
- A person who starts a job can approve it through a service principal, when they
  also hold a token of it and the requirement names it. The owner accepts this.
  The mark of decision 4 makes the case visible, and "humans only" prevents it.
- A stolen token of a named principal can approve until someone revokes the token
  or takes the principal off the requirement. The limits of decision 8 make the
  effect smaller.
- No tag shipped the old rule. ADR 431 decision 3 applies, so there is no
  migration.
- The change `machine-approvals` builds decisions 1 to 7, 9 and 11. The limits of
  decision 8 and the effects of decision 10 get changes of their own.
