---
rfc: 53
title: Terraform CLI support
status: dropped
created: 2026-10-10
---

# RFC 53. Terraform CLI support

Status: dropped on 2026-12-19 by the owner. The project supports OpenTofu
only. See the Outcome.

## Problem

Many teams still run the Terraform CLI. Every TFE alternative (OTF, Terrakube,
OpenTaco, Scalr) and every PR tool supports it. ADR 12 supports a tool only
once the e2e suite drives its real CLI, and RFC 1 tests OpenTofu only.

## First ideas

- Add the Terraform CLI to the e2e suite over the same TFE-compatible API.
- Note the license (BUSL) for test use, and say in the docs which versions are
  tested.

## Open questions

- Is Terraform a separate tool in ADR 12's sense, or the same adapter with a
  second CLI?

## Outcome

Dropped (owner, 2026-12-19). The owner: "We do not support Terraform. We
don't name it. Its license prevents us from doing so." Issue #5460 withdraws
the support. Issue #5461 renames the TFE-compatible API to an OpenTofu name,
last in the backlog.

One exception stays. The configuration block that the OpenTofu CLI reads to
find the remote backend, `terraform { ... }`, is protocol syntax that
OpenTofu supports. The docs and the tests keep it verbatim. The owner: "I
don't think we can get around that, and OpenTofu supports this. Eh,
whatever. I guess this is fine."
