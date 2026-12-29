---
rfc: 153
title: Which address can every namespace publish under?
status: accepted
created: 2026-12-27
adr: 473
---

# RFC 153. Which address can every namespace publish under?

Status: accepted. The owner chose option 3 on 2026-12-27.

## Problem

A team named `Team_A` cannot publish under its name. ADR 269 decision 4
requires lowercase letters, digits and single dashes. Issue #1228 asks for
an address the team can use without renaming. PR #5588 added install by
namespace ID. Publication still checks the name.

## Options

1. Keep the restriction. Teams with existing names outside the subset remain
   unable to publish.
2. Let teams reserve a readable slug. This adds a second naming system,
   collisions with names and IDs, and a retention policy for old addresses.
   Folding case or replacing punctuation also merges distinct names.
3. Accept the existing immutable ID for both operations. It costs a lookup
   and is harder to type, but users can copy it and it already works in
   install addresses. Existing safe names keep working.

## Proposal

Choose option 3 for providers and modules. Keep the configured host check.
An ID identifies a namespace and conveys no rights. Resolve it once for
authorization and check the same binding when using the namespace.
Retain existing grants, keys, versions and audit ownership.

## Open questions

None.

## Checklist

- [x] Tolerates asynchronous replication between installations. Resolution is
  local and publication uses the existing namespace fence (ADR 248).

## Outcome

[ADR 473](../adr/0473-registry-namespace-ids.md) records the decision.
