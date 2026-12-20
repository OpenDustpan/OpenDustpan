## Context

The view groups the keys with the prefix `ipAllowlist.` of the namespace settings resource and adds no rule (ADR 212 decision 7, path table of ADR 210).

## Decisions

1. **A view, not a resource.** The view reads and writes through the settings service, so the revision, the `ETag` and the audit entry are the same as for the settings route.
2. **Actions.** The settings actions plus `namespace:manage-ip-allowlist` govern a read and a change (owner decision 10). `settingExtraActions` gets the namespace scope for this key.
3. **The credentials of the settings resource.** The view takes the credentials that the settings route of the namespace takes. A session-only rule would be a rule of the view, and ADR 212 decision 7 (owner decision 2026-10-18): "A view adds no setting and no rule of its own." An access token keeps the fresh-step rule of the settings resource: it narrows the list, and a widen needs the fresh step when the step is on (ADR 385).

## Contract

| Item | Value |
| --- | --- |
| Route | `GET`, `PATCH` `/api/dustpan/v1/namespaces/{namespace}/settings/ip-allowlist`. |
| Label | NEW entry in `joinLabels` (`internal/api/server/operations.go:188`). |
| Actions | Settings actions plus `namespace:manage-ip-allowlist`; `settingExtraActions` (`internal/api/server/settings.go:469`). |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | A widen without a fresh step is refused, as on the settings route. | A widen made with an access token gives 403 `mfa.fresh-step-required` while the step is on. |
| HTTP handler | A caller without the action is refused. | `namespace:read-settings` only gives 403. |
| HTTP handler | A widen needs a fresh step. | A widen without a step gives 403. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| `PATCH` | The list is invalid. | Fix the list. | No change is stored. |
