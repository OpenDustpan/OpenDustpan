---
version: 1
---

## Problem

A developer updating unit settings sends the ETag returned by a read. The unit settings API requires one quoted version, as documented in `docs/reference/unit-settings-api.md` under the write rules.

## Evidence

On eb40e27f9 the handler read only the first If-Match header and parsed a signed integer. Seven cases in TestIfMatchMustBeOneStoredVersion changed the store. A present empty header also received the missing header response.

## Fix boundary

Require one exact tag for a unit settings PUT or DELETE and a namespace defaults PUT. Preserve the existing status codes for missing and stale versions. Bulk updates use a different input format.

## Check

Run TestIfMatchMustBeOneStoredVersion and TestUnitSettingsAPI.

## ADR check

ADR 270 decision 8 says “Every update and delete sends `If-Match`.” It also says “A conflict changes nothing.” The check enforces the existing write precondition.

## Open questions

none

The unit settings API reference already specifies 400 for malformed values, 428 for absence and 412 for stale versions.
