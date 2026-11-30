## Context

A group member may gain reach when the reach of a target principal grows after the grant. The owner decided to keep growth and flag each widened edge until a covering person acknowledges or revokes it. No flag record exists on main.

## Decisions

1. One unexported type with a constructor holds the invariant. The write path takes it, so no caller skips it.

## Risks

- A concurrent write can change the reach. The write transaction rechecks it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store refuses a write with no proof. | Write with no proof. Expect refusal. |
| service | The service builds the proof and fails closed. | Remove the check. The refusal test fails. |
| HTTP handler | The handler validates input and maps sentinels. | Send a malformed ID. Expect 400. |
