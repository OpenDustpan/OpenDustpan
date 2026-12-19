---
version: 1
---

Issue: #949.

## Problem

A namespace administrator expects a provider download to match the published digest. The archived change `artifact-registry-private-provider` requires the server to check it before sending bytes.

## Evidence

On 92c61f8af, TestProviderFileIntegrity returned readers for a changed archive, checksums file and signature. Each replacement had the original length.

## Fix boundary

Verify the selected provider file, refuse a mismatch and audit it. Track the durable file flag and version filtering separately in the remaining tasks.

## Check

Run TestProviderFileIntegrity, TestProviderFileSize, TestProviderFileCapacity and TestRegistryFileRefusal.

## ADR check

No ADR is touched. The file check leaves the version transitions of ADR 419 and ADR 422 alone.

## Open questions

none

The existing Serve provider download requirement specifies the response and audit on mismatch. The published digest determines which bytes to serve.
