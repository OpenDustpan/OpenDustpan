## Why

**Persona: embedder.** An embedder runs the purpose key conformance suite against a store adapter.

The check "an error holds no part of the key or the MAC" built its changed MAC with a fixed first byte of 0. When the first byte of the real MAC was 0 (1 run in 256), the "changed" MAC equaled the real MAC. Then `Verify` returned nil and the test failed.

## What Changes

- The test copies the MAC and flips the first byte (`mac[0] ^ 0xff`), so the changed MAC always differs from the real MAC.
- No product behavior changes. No spec names this test.

## ADR check

No ADR applies. The change touches a test only.

## Open questions

none
