# 438. The execution settings file and who selects its source

Status: accepted · 2026-12-21. Records decisions of the project owner of 19 and 21 December 2026 on the questions of [issue 4843](https://github.com/OpenDustpan/OpenDustpan/issues/4843). The lead passed on the answers of 21 December 2026 that are not on the issue.

Changes:

- Changes ADR 417 decision 3: the pinned branch of the execution settings can be a branch with no protection. Decision 3 below gives the setting.
- Extends ADR 417 decision 2: the file, its fields and the action for each selector.
- Changes ADR 411 decision 2: a preview can read the execution settings, and never a rule, from the branch under review.
- Changes ADR 101 decision 8: the commands can also come from the settings file or from a profile that the unit selects.
- Extends ADR 418 decision 5: the named action that sets the preview mode is `unit:manage`.

## Context

ADR 417 lets a unit take its execution settings from a profile or from the
repository. It names no file, no format and no action for the selectors. It
also reads the repository settings only at a protected revision. Some plans of
the Git hosts do not offer branch protection.

ADR 434 lets the cluster add a cloud identity to the pod. ADR 417 does not say
which step can use this identity.

## Decision

1. **One file (owner, 21 December 2026).** The repository file is
   `.opendustpan/execution.yaml`. It holds only the image, the commands for
   each operation kind and the timeouts. A profile holds the same block. The
   server refuses a file with any other field.
2. **The size limit (owner, 21 December 2026).** The block has a limit of
   64 KiB. The limit counts the block only, and not the other parts of a
   profile. The server checks it at the write of a profile and at the read of
   the file.
3. **The pinned branch (owner, 19 and 21 December 2026).** The unit pins the
   branch of its execution settings. The default is the protected branch. The
   unit setting "require a protected branch" is off by default. The API shows
   its effective value and the protection status of the pinned branch. The rules
   for gates and approvals still come only from the trusted source.
4. **The branch under review (owner, 19 December 2026).** A unit can let a
   preview use the execution settings of the branch under review, with the
   modes of ADR 418.
5. **The commit of an apply (owner, 21 December 2026).** An apply uses the
   execution settings at the commit SHA of its plan. It does not read the
   branch again.
6. **Who selects (owner, 21 December 2026).** The action `unit:manage` sets the
   source of the execution settings, the pinned branch and the preview mode.
   The source of the rules needs a stronger action, because that choice decides
   who writes the rules. The lead gave the other actions on 21 December 2026:
   - The source of the execution settings and the pinned branch also need
     `unit:define-steps`. They decide which commands run, as custom steps do
     (ADR 101 decision 8).
   - The source of the rules needs `namespace:manage-gates`.
   - A refusal names the missing action.
7. **The move of stored steps (owner, 19 and 21 December 2026).** The server
   refuses the start of an operation if the unit stores custom steps and selects
   another source. The refusal gives one command that moves the steps into a
   profile. The command names its target profile. It gives a warning when the
   unit does not select that profile. The server never moves the steps itself.
8. **The cloud identity of the pod (owner, 21 December 2026).** The cloud
   identity that the cluster gives the pod reaches each step, also a hook. The
   documentation says so. ADR 418 decision 7 still limits the identity of a
   preview of an untrusted ref.

## Consequences

- A person with `profile:write` changes the commands of each unit that selects
  that profile, also without `unit:define-steps` on those units. The unit gave
  that right when a person with `unit:define-steps` selected the profile.
- A person who can write to an unprotected pinned branch can change the image
  and the commands of the next plan and of its apply. The API shows this state,
  and the unit can require a protected branch.
- A hook can act with the cloud identity of the pod. A team that does not want
  this gives the pod no cloud identity, or uses the strict pod check of ADR 427
  decision 4. Credentials that OpenDustpan delivers still go only to the tool
  step (ADR 134 decision 7).
- A stored profile with an execution block above the limit cannot exist, so a
  start does not fail because of the size of a profile.
- A person with only `unit:manage` cannot move a unit to rules that this person
  writes, and cannot select commands that this person writes.
