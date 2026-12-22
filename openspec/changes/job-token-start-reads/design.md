# Design

## The read

`identity.JobTokenRule` gets `AuthorizeStartupRead`. It reads the unit of the
job on each request, compares the namespace, removes the administrator marks and
asks the authorizers behind it. `JobTokenRule.Authorize` still refuses each
namespace object, so no other route opens.

The authorizers in the chain pass the question "which grant opens this
namespace" on. The IP allowlist gate checks the client address before it passes
the answer back.

The TFE adapter has a route scope for this read, `ScopeStartupRead`. Only the
entitlement set uses it. A job token on another discovery route gets the 404.

## Layers and hostile tests

| Layer | Attack | Test |
| --- | --- | --- |
| The rule of job tokens | Another organization, an ended job, a starter with no grant, a mixed credential | `TestJobTokenStartupRead` |
| The rule of job tokens | An administrator mark on the token | `TestJobTokenStartupReadClearsElevation` |
| The rule on discovery | A job token asks for the discovery grant | `TestDiscoveryGrantThroughTheRules` |
| The IP allowlist gate | A client address outside the list | `TestGateDiscoveryGrantChecksTheAddress` |
| The HTTP handler | The workspace list, an invalid grant ID, an authorizer that allows everything | `TestJobTokenDiscovery` |
