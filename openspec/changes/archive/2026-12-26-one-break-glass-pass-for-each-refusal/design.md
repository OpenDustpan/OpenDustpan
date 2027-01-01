## Context

The issue of a pass reads the decision record of the refused write. Nothing marks the record as used.

## Decisions

1. **One pass for each record.** The table of the passes has a unique index on the namespace and the record. The insert stores no row when the index holds the record, so two requests at once give one pass. The row stays after the use and after the 15 minutes, so the record never gives a second pass.
2. **24 hours.** A record gives a pass in the 24 hours after the refusal. The lead decided the number on 2026-12-23, and the project owner knows it. It is a constant and not a setting. The limit is long enough for a night and short enough that the reason still fits the write.
3. **The new record is the way out.** A person who needs another pass tries the write again. If the gate works again, the write goes through, and no pass is necessary.

## Structure

`gate.CheckBreakGlassRecordAge` holds the age rule. The service and the store both call it. The port `gate.BreakGlassStore` promises both limits, so the conformance suite tests each store.

## Risks

- The time of the record and the time of the issue can come from two servers. A difference between their clocks moves the limit of 24 hours by the same amount. A record more than 5 minutes in the future gives no pass, so the limit moves by 5 minutes at most in that direction.
- The limiter of the denied audit entries counts repeated refusals of one cause in one minute as one entry, as for each other refusal.
- A restore of a backup brings back no pass. So a record of the last 24 hours that the restore brings back can give a pass again. The issue still needs the action, a fresh sign-in and an audit entry.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The age of the record. | A record of more than 24 hours ago gets no pass, with a store that checks nothing. |
| store transaction | The record exists in the namespace, and its age. | A pass for an unknown record, a record of another namespace and an old record is refused, with no audit entry. |
| unique index | One pass for each record. | Eight issues at once for one record give one pass. |

## Threat model

| Boundary | STRIDE | Threat | Guard | Hostile test |
| --- | --- | --- | --- | --- |
| HTTP route | E | A person collects many passes from one refusal and writes many times. | The unique index. | The second request answers 409. |
| HTTP route | E | A person uses an old refusal for a new write that nobody looked at. | The age of 24 hours. | The request for an old record answers 409. |
| audit log | R | Many passes point at one refusal, so nobody can match a write to its reason. | One pass for each record. | The refused issue writes no entry of an issue, and writes a denied entry. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Issue of the pass | The answer gets lost after the commit. | The person tries the write again and asks with the new record. | The first pass stays unused and expires. |
| Issue of the pass | The transaction fails. | The person asks again with the same record. | No pass and no entry. |
