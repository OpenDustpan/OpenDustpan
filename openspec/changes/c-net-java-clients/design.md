## Context

A developer who automates namespaces, units, and jobs from .NET and Java services wants typed clients that match the stable REST API instead of handwritten HTTP. Each client has its own gate:

- **C#**: the REST API is stable (#1281), and the Go, Python and TypeScript clients have landed (`docs/roadmap.md`, #966).
- **Java**: enough users ask for it. The owner deferred this client on 2026-10-20 (#1281). A stable REST API alone does not start it.

Neither gate has passed, so no client work starts now.

This change records the deferred work and its gates. It changes no server code, no route, and no schema.

## Decisions

1. **No code now.** The change adds no client, no generator output, and no docs page change. Raw HTTP against the tool-neutral REST API stays the path until a client ships. A Java team can also generate its own client from the public API description, or run a command of the OpenDustpan command-line client that has JSON output (#1281). Today only `opendustpan runner pools list` has it.
2. **Generate from the API description when a gate passes.** When the gate of a client passes, extend the existing client generator to emit that language from the same API description. The work on C# does not wait for Java. One generator and one release pipeline cover each language, so no second source of truth and no new tool.
3. **Future clients follow the masked-read and fenced-write rules.** Reads use the masked state shape and the separate reveal call. Writes carry the fence. These rules are decided already and need no new decision at the gate.

## Structure

No new structure now. The bug class is a second source of truth for client shapes; the single API description plus the single generator is the structure that removes it. When the gate passes, the new generator templates are unexported template sets of the existing generator package, built only through its existing constructor.

No custom analyzer and no new tool. A new generator dependency needs the owner.

## Risks

- .NET users keep using raw HTTP until the C# client ships, and Java users have no planned client. No docs page says this yet.
- A toolchain choice made before the gate would add a dependency too early. The choice stays open until the gates pass.
