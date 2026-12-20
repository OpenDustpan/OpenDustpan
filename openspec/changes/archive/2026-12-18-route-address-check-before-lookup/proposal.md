---
version: 1
---

## Why

**Persona: namespace administrator.** The namespace administrator sets an IP allowlist so that a client outside the allowed networks learns nothing about the namespace. The shared route wrapper `route.Enforce` runs the authentication, then the resolver of the route, then the authorization. A resolver that reads the target answers 404 for an unknown object before the allowlist runs. So a caller from a refused address can tell an object that exists (403) from one that does not exist (404). Only the drift, jobs, runner, runner pool, settings, triggers and object context adapters check the address before their lookup.

Issue: #2180.

## What Changes

- `route.Enforce` checks the client address against the IP allowlist of the namespace in the path, between the authentication and the resolver. An address refusal and an authorizer error stop the request with one audit entry. A policy refusal continues to the check of the route, which records it once. A path with no namespace, or a name that no namespace can have, continues to the resolver.
- The address checks of the adapters stay as defense-in-depth layers. They move onto the shared check when their adapter moves onto `route.Enforce`.

Out of scope: a move of the drift, jobs, runner, runner pool, settings and triggers adapters onto `route.Enforce`. No new route, action, error code or schema change.

## Usability

- A client outside the allowlist gets the same `403` with the code `access.ip-not-allowed` for each object of the namespace, whether it exists or not. The guide of IP allowlists already says that the answer is `403`.

## ADR check

- The security rules of `CLAUDE.md`: each layer stops the attack alone, and the server fails closed and audits each refusal.
- The IP allowlist ADRs: the namespace list is checked after the authentication. This change keeps that order and adds the check before the lookup.

No conflict with an owner-tagged ADR.

## Open questions

none
