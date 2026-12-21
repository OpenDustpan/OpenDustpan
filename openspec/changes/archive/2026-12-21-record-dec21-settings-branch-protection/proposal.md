# Record the decision on protection of the pinned settings branch

Part of #4843

## Problem

The operation-settings proposal still asks whether the unit must pin a
protected branch. The default branch choice and the protection requirement
are separate decisions.

## Evidence

The [19 December decision](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871796656)
gives the default pin. [Item 1 on 21 December](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388)
makes protection optional and specifies both values that the API must show.

## Fix boundary

Update the operation-settings proposal, design and review tasks only.
Leave the capability open for the remaining answers and independent review.

## Check

Compare the three documents with item 1. Check that tasks 0.1 and 0.2
remain open. Run `make docs-lint` and `make openspec-validate`.

## ADR check

The [capability ADR check](../../operation-settings/proposal.md#adr-check)
covers ADRs 411, 417 and 418. ADR 417 decision 3 says "Rules always come
from the trusted source." The owner requires an ADR at implementation for
the change to the protected revision requirement for execution settings.

## Open questions

none

What does item 1 settle? It answers finding 1 and specifies API reporting.
Does it change the source of rules? Item 1 keeps the trusted source.
