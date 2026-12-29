---
version: 3
---

Issue: #1228 (item 2). Item 1 (the h1 hash) is on main. An earlier version of this proposal also named #1291.

Version 1 (8e4836437) proposed a stored slug. Version 2 (#5588) added ID installs and excluded publishing outside the safe subset under ADR 269 decision 4. Version 3 follows RFC 153 and ADR 473. The owner chose the existing ID for publishing and installs.

## Why

**Persona: namespace administrator.** A namespace administrator publishes private providers and modules for teams that run `tofu init`. The registry address holds the name of the namespace. A name does not promise that it always belongs to the same namespace. The ID does: it belongs to one namespace for ever. The administrator needs an address that keeps this promise.

The user path:

1. **API.** Read the `id` of the namespace from `GET /api/server/namespaces`.
2. **Publish.** Register the key and upload by name. For a name such as `Team_A`, use the ID on the provider or module version PUT.
3. **CLI.** Write the ID in the `source` of the provider or the module, and run `tofu init`.
4. **Docs page.** Read "Use an address that never changes" in `docs/guides/private-registry.md`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The address holds an ID that no namespace has. | 404 with the code `registry.not-found`, or 403 when the token has no `registry:read` on the installation. | `curl .../api/server/namespaces` |
| The token has no `registry:read` on the namespace. | 403 with the code of the denial. | Ask the namespace administrator for the grant. |

## What Changes

- The install routes of the registry (providers, modules and the provider mirror) accept the namespace ID in the place of the namespace name. The registry slug of a namespace is its ID.
- The server refuses a new namespace whose name has the form of an ID. A stored namespace with such a name stays readable under its ID.

- The provider and module version PUT routes accept the ID alongside safe names. A denied publish returns 403. Check the registry:publish grant on the target namespace.

Out of scope:

- A slug that an administrator sets by hand. RFC 101 leaves it open.
- Other API routes under `/api/dustpan/v1/namespaces/{namespace}/registry`. They keep the name.
- The package lookup of the Pulumi CLI. It keeps the name, so it does not get the promise of the ID. Main cannot delete a namespace today, so no name can be used again. #961 plans the delete, and #5615 holds the problem of a name that is used again.

Version 2 dropped the requirement "read releases by namespace name" of the earlier version. It said that a read derives a storage slug from the name with the helper of the publish. Main has no such helper and stores no slug: a registry row holds the namespace ID, and the store finds the ID of the name in the same statement. The rule for an unsafe name on a read stays in the scenario "Hostile value".

## What main already does

- Each namespace has a stable ID of the form `ns-` and 20 lowercase letters and digits (`pkg/namespace/namespace.go`, `NewID`). The form is in the registry-safe subset. The column has a unique index in both dialects.
- Registry rows hold the namespace ID, not the name (change `registry-key-namespace-id`, archived).
- `profile.NamespaceResolver` finds a namespace by its ID. Both SQL adapters implement it, and `pkg/profile/profiletest` is its suite.
- `GET /api/server/namespaces` shows the ID of each namespace that the caller may read.

So the parts of the first version that stored a slug are not needed: the column `registry_slug`, the port `SlugStore`, the suffix on a collision, the write at the first publish and the column `key_namespace`. A stored copy of the ID could only differ from the ID by a mistake.

The first version also named a rename of a namespace. Main has no rename. The ID stays the same if a later change adds one.

## ADR check

**ADR 269: Private providers and modules** (decisions 1 to 3 are owner decisions, decision 4 is not). Decisions 4 and 6 apply. ADR 345 changes decision 11. ADR 473 amends decision 4.

- Quote (decision 4): "A private address has the host of the server and the namespace of OpenDustpan."
- Effect: an address with the ID names the same namespace. The host check stays.
- Quote (decision 4): "Only a name in the registry-safe subset can publish: lowercase letters, digits and single dashes, with no dash at the start or the end".
- Effect: ADR 473 (owner) amends this rule, “Allow the namespace ID for publishing and installs”. The restriction still applies to literal names.
- Quote (decision 6): "A namespace never reads the registry of another namespace".
- Effect: the read action is checked on the namespace that has the ID.
- Conflict: none under ADR 473.

**ADR 362: a stored reference uses the stable ID.** Quote (`CLAUDE.md`): "Use the stable ID for each stored reference to an entity that a user can rename, or remove and make again." A `source` in a configuration is such a reference, and it can now hold the ID. Conflict: none.

**ADR 426: registry file URLs use a purpose key of the session key ring** (owner decision). Quote (decision 3): "The MAC input holds the format, the kind of file, the expiry and the address of the file, each one with its length." Effect: the documents that are read under the ID hold file URLs with the name, as before. The input and the validity of the URL do not change. Conflict: none.

**ADR 257: the registry protocols of the tools.** The routes and the documents do not change. Conflict: none.

## Open questions

none

Questions considered and answered:

- What if the name of a namespace has the form of an ID? The value is always an ID. The namespace is not served under that name, but it is served under its own ID. A fallback to the name would let one namespace take the address of another one. New names of this form are refused, and the lookup is safe without that refusal, because an old database can hold such a name.
- Does the answer show that an ID exists? No, not to a caller without `registry:read` on the installation. An unknown ID and a known ID without a grant both answer 403, as the other routes of a namespace do for a name.
- Does OpenTofu see two providers? Yes. The guide says to use one address in a configuration and in its state.
