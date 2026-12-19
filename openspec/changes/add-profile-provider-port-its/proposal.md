---
version: 8
---

Issue: #1013, #1079.

## Why

**Persona: embedder.** An embedder writes a profile provider that reads logins, secrets or outputs from an outside system. The embedder needs one stable port, one conformance suite and one guarded outbound path, so each adapter behaves the same and cannot reach a private address by default.

The user path this change must make work:

1. **SDK.** Read the provider port and the suite in the SDK and write an adapter against the fake remote.
2. **Server start.** Start the server with the adapter registered and read settings for allowed networks and CA certificates.
3. **API.** Open a profile that calls the adapter and read the mapped error on refusal.
4. **Docs page.** Follow the configuration reference for profileProviderNetworks and profileCACertificates.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Two adapters register the same kind and name. | The server refuses to start and names the duplicate kind and name pair. Remove one registration and start again. | `opendustpan serve` |
| The remote system refuses the credential. | The open fails with the remote refused message and the log holds no secret value. Fix the credential, then read the profile. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}` |
| The remote address is not in the allowed networks. | The open fails with the address refused message. Read the effective networks value. | `GET /api/dustpan/v1/settings` |

Evidence for the claims above:

- The provider package holds the refused-request sentinel. Proof: pkg/profile/provider/provider.go:28: ErrRemoteDenied = errors.New("the remote system refused the request")
- The provider package holds the not-found sentinel. Proof: pkg/profile/provider/provider.go:31: ErrRemoteNotFound = errors.New("the remote system has no such value")
- A RunProvider suite with a fake-remote harness exists. Proof: pkg/profile/provider/providertest/providertest.go:71: func RunProvider(t *testing.T, h *Harness)
- No Rotator conformance suite exists on main. Proof: rg -n -F --glob '!*_test.go' 'RunRotator' pkg internal cmd matches 0 lines
- No Rotator port exists on main. Proof: rg -n 'type Rotator ' pkg internal matches 0 lines
- No profile provider setting exists on main. Proof: rg -n 'profileProviderNetworks|profileCACertificates' --glob '*.go' pkg internal cmd matches 0 lines
- No provider adapter on main calls the network. Proof: rg -n 'egresshttp' internal/profileproviders pkg/profile matches 0 lines
- The egress package has the HTTPSOnly guard. Proof: pkg/egress/egress.go:58 holds HTTPSOnly

## What Changes

- Add the Rotator port and RotatorSpec in pkg/profile/provider, with the request and result checks
- Add RunRotator to providertest, with a goleak check
- The adapter registry also holds rotators and refuses two rotators with one name at start; Registry.Rotate and Registry.Retire check each call
- Add egresshttp.ProviderClient with NoRedirect, HTTPSOnly and the dial guard of the provider networks of the namespace; the 1 MiB limit and the 16 parallel calls per host wait for the first HTTP adapter
- Add installation settings profileProviderNetworks and profileCACertificates through internal/cli/settings.go; the networks name namespace IDs, not names (ADR 362 decision 1)
- Harden source fetch with validHost literal refusal, pinned Fetcher dial and Checkout containment (moved to #1079)

Out of scope:

- Each built-in cloud, Vault, Keycloak, Doppler, Infisical or 1Password adapter
- secrets/external and login/external adapter paths that need the namespace issuer to sign
- Rotation execution and rotation leases

Depends on:

- open-profile-serve-open-sessions

## Usability

Where the path still costs the person time or surprises them:

- An embedder finds the port, the Spec shape and the fake remote through the guide in the same pull request.
- A duplicate adapter name fails at server start, not at first open.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- RunProvider suite exists with a fake-remote harness. (`pkg/profile/provider/providertest/providertest.go:71`)
- ErrRemoteDenied exists in the provider package. (`pkg/profile/provider/provider.go:28`)
- ErrRemoteNotFound exists in the provider package. (`pkg/profile/provider/provider.go:31`)
- HTTPSOnly guard exists. (`pkg/egress/egress.go:58`)
- Provider and TokenSource ports and the sentinels exist. (`pkg/profile/provider/provider.go:26`, `Provider`, `TokenSource`)
- The registry refuses two providers with one kind and one name. (`pkg/profile/provider/registry.go:23`, `NewRegistry`)
- The domain depguard rule holds all of `pkg/profile` with `**/pkg/profile/**`, and the adapters live in `internal/profileproviders`. (`.golangci.yml:325`)
- The settings resource holds a database setting that a flag, a variable or the file locks, like `egress.allowPlainConnections`. (`pkg/egress/plainconn/plainconn.go`, `SettingDeclarations`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 206: The profile provider port, rotators and conformance suites** (owner-tagged: decision 8).

- Decisions that apply: 1 (current), 2 (current), 3 (current), 5 (current), 6 (current), 7 (current), 8 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The registry refuses two adapters"
- Quote: "An adapter gets its HTTP client from the wiring, never from `http.DefaultClient`"
- Quote: "Errors. `pkg/profile` holds the sentinels of the port:"
- Effect: The change adds the ports, Spec, the sentinels, the suites, the registry and the one outbound client as the decisions state. Decision 8 is owner-tagged and the change follows it without any wording change.
- Conflict: none.

**ADR 207: The built-in profile providers** (not owner-tagged).

- Decisions that apply: 1 (current).
- Changed by: ADR 273 changes decision 7; ADR 286 changes. Chain to the end: ADR 273, ADR 286.
- Current rule: this ADR, with ADR 273, 286.
- Quote: "The value of `use` in a block is `<kind>/<name>`."
- Effect: The registry uses the kind and name pair of the use value.
- Conflict: none.

**ADR 208: The external adapter protocol** (not owner-tagged).

- Decisions that apply: 6 (current), 7 (current), 10 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The server sends at most 16 calls at the same time to one host,"
- Effect: The outbound path reuses the error table, the body limit, the timeout and the parallel-call limit.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026** (owner-tagged: decision 1).

- Decisions that apply: 1 (current).
- Changed by: ADR 363 extends decision 2. Chain to the end: ADR 363.
- Current rule: this ADR, with ADR 363.
- Quote: "Every stored reference to an entity uses the stable ID of the entity when a user can rename the entity, or delete and recreate it."
- Effect: ADR 206 decision 6 says that each entry "names the namespaces". ADR 362 is later and owner-tagged, so an entry of profileProviderNetworks holds namespace IDs (`ns-...`), not namespace names.
- Conflict: none. The change follows the later owner decision.

**ADR 272: The public SDK surface** (not owner-tagged).

- Decisions that apply: 4 (current).
- Changed by: ADR 364 extends decision 4. Chain to the end: ADR 364.
- Current rule: this ADR, with ADR 364.
- Quote: "Any other package moves to `internal/`."
- Effect: a new package in `pkg/` must be part of the SDK, and the job proxy core links only `pkg/egress` of this module (`pkg/jobproxy/deps_test.go`), so `pkg/egress` cannot import `pkg/namespace`. The rules of the networks, the CA bundle parse and the settings declarations therefore live in `internal/egress/providernet`, and use the checks of `pkg/egress` (`CheckAllowedRange`, `CheckAddr`, `CheckURL`). ADR 206 Consequences says "`pkg/egress` gets the setting of decision 6"; that line is a consequence, not a decision, and ADR 272 is the later rule for the package layout.
- Conflict: none.

**ADR 385: A fresh step is opt-in** (owner-tagged: decisions 1, 2, 3).

- Decisions that apply: 2 (current), 3 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "When the setting is off, the server asks a person for no fresh authentication."
- Effect: the fresh step of a wider network list or a new CA (ADR 206 decision 6) applies only while `freshAuthEnabled` is on. The spec delta says so.
- Conflict: none.

**ADR 212: The planner role, SMTP settings, fresh MFA for weaker settings and approvals, trusted proxies, restore audit entries, the branding preset and one settings API** (owner-tagged: decision 3, 7).

- Decisions that apply: 3 (changed), 7 (current).
- Changed by: ADR 227 changes decision 3; ADR 232 changes decision 6; ADR 235 changes decision 6; ADR 301 extends decision 2; ADR 365 changes decision 5. Chain to the end: ADR 227, ADR 232, ADR 235, ADR 301, ADR 365, ADR 320, ADR 339, ADR 354, ADR 288, ADR 332.
- Current rule: this ADR, with ADR 227, 232, 235, 301, 365.
- Quote: "The installation has one settings resource, and each namespace has one:"
- Effect: The two settings live in the one settings resource, and a weaker list needs a fresh MFA step.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- How do provider adapters reach the network? ADR 206 decision 6: one outbound client from the wiring with NoRedirect, HTTPSOnly, dial guard and 1 MiB limit.
- What does the conformance suite cover? ADR 206 decision 8 lists the cases. ADR 208 decision 10 adds the external cases, which are later work.
- Does this change ship a built-in cloud adapter? No. The issue keeps them out of scope.
- What happens on a duplicate adapter name? ADR 206 decision 2: the registry refuses it at start.
- What happens when 16 calls to one host run at the same time? Extra calls wait within the timeout and then fail with ErrUnavailable. The limit holds per server process (ADR 208 decision 7).
- What happens to an open in flight at a restart? No automatic retry. The open fails with no partial values stored, and the caller opens again.
- How does an entry name its namespaces? By namespace ID (ADR 362 decision 1), or `*` for each namespace.
- Can an entry open an address outside the private ranges, for example 100.64.0.0/10? No. An entry opens RFC 1918 and unique local addresses only, as `--git-host-allowed-ranges` does. A public address needs no entry. Loopback, link-local, metadata and the other reserved ranges stay refused.
- How does an operator give a PEM bundle in a setting that holds one line? As base64 of the PEM bundle. The settings resource refuses a line break in a value.
- Why is a slot count of 1 refused? A rotation writes into a slot that holds no current credential (ADR 202 decision 8). With one slot, the only slot holds the current credential, so no rotation can run.
- Does the server call a rotator in this change? No. The rotation record, the lease and the routes are #1016. This change adds the port, the suite and the registry calls that #1016 uses.

Drafted by the spec factory of the spec compiler from the roadmap, the issues and the ADRs. Every quote, path and ADR citation was checked by code.
