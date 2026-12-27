---
version: 1
---

Issue: #1228 item 2.

## Why

A namespace administrator needs to publish from `Team_A` and install the
release with `tofu init`. The original change at 8e4836437 proposed a slug.
The owner chose the existing immutable ID in RFC 153. Keep the directory
name for issue history.

## What Changes

Allow the namespace ID on the provider and module version PUT routes.
Keep safe names. The registry guide shows how to list IDs, register a
key and upload by name, then publish and install by ID.

## Usability

Copy the ID from `GET /api/server/namespaces` when a name fails validation.
A denied publish returns 403. Check the token's publish grant on the
target namespace. Keep one source address in configuration and state.
Changing the source can change which provider OpenTofu selects.

## What main already does

PR #5588 added ID resolution for installs. At 7e49dafa5 the publish
routes still call resolveNamespace and Address.Validate refuses Team_A.

## ADR check

ADR 269 decision 4 (product manager) says “Only a name in the registry-safe
subset can publish”. ADR 345 changes decision 11 only. ADR 473 (owner)
changes decision 4, “Allow the namespace ID for publishing and installs”.
This is the current rule. The exact host and namespace isolation still apply.

## Open questions

none

The owner selected IDs over a second slug. Existing ID resolution answers
how to find a namespace and prevents collisions with names.
