# Record the December 19 operation settings decisions

Part of #4843

## Problem

A maintainer reading the December 19 decisions in order could apply the
preview choice to rules. The last correction restricts that choice to
execution settings. The maintainer also needs to see which questions
still block implementation.

## Evidence

- The [branch default](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871796656)
  and [preview addendum](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776)
  describe the pin, file diff, exact commit and future ADR.
- The [per-unit decision](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871853177)
  covers source selection, API visibility and audit. The
  [correction](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871880190)
  keeps gate and approval rules trusted in every mode.
- The [size and custom step decision](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871862151)
  sets the document limit and the refusal at operation start.
- The [independent review of e3594222](https://github.com/OpenDustpan/OpenDustpan/pull/5486#issuecomment-7900998065)
  identified eight gaps. The [numbered findings](../../operation-settings/proposal.md#open-questions)
  record the blockers (branch protection and ambient identity), command,
  authority, move target, profile size, commit selection and related work.

## Fix boundary

Update only the operation-settings proposal, design and tasks to record
these decisions and gaps. Leave the capability, its review gate and the
future ADR open. This record changes no specification or runtime behavior.

## Check

Compare the three documents with each linked comment and each numbered
finding. Check that tasks 0.1 and 0.2 remain open. Run `make docs-lint`
and `make openspec-validate`.

## ADR check

The [capability ADR check](../../operation-settings/proposal.md#adr-check)
traces owner decisions 411, 417 and 418. ADR 417 decision 3 says "Rules
always come from the trusted source." The protected revision requirement
still applies. This record leaves the branch question to the owner.

## Open questions

none

Which statements belong in the record? The five owner comments above
establish the accepted subset, with the correction last. What does the
review establish? It identifies gaps to track in the capability proposal.
It gives no owner answers or approval to implement.
