---
rfc: 142
title: The match and the stored form of an hours approval
status: discussing
created: 2026-12-05
---

# RFC 142. The match and the stored form of an hours approval

Status: discussing. This RFC edits no ADR. It is security text: it decides what an approval of Dusty allows. RFC 139 is accepted (ADR 402), so this question gets a new RFC.

## Problem

ADR 402 decision 3 (owner) adds the scope "allow for N hours" to the approvals of Dusty. Its words on the match:

> It matches the same action on the same object, by the stable ID of the object (ADR 362). It does not match another object of the namespace. The server stores the action and the object ID with the approval. (owner, 2026-12-05)

Its bounds: N is a whole number from 1 to 24 under the administrator cap. A value out of bounds is refused, never clamped. The scope is off for `operate` by default. The end of the session does not end it. It ends at the grant time plus N hours, at a revoke, or when an administrator disables the person, Dusty or the grant of the namespace. It is never renewed. The grant, each use, the expiry and the revoke each write an audit entry.

ADR 402 "Consequences" leaves one item open: "The design of each change can keep an hours approval as an approval rule of item 7 or as an approval object of its own. Both forms hold the same fields and the same audit entries."

The changes `dusty-run-names-delegation` and `revoke-stops-work` need one answer (`revoke-stops-work` question 6).

## A conflict with the first proposal

A first proposal said: "its own approval object, matching action family + unit stable ID, with an expiry". Two parts of it conflict with the owner's words:

- **Action family.** ADR 402 decision 3 says "the same action". An action family (RFC 139 item 7) holds many actions. A match on the family allows actions that the person did not see. This RFC does not offer it.
- **Unit stable ID.** ADR 402 decision 3 says "the same object". A unit is one kind of object. A match on the unit ID only does not cover an approval on another object, for example a change order or a namespace setting. This RFC uses the object stable ID.

So the open question is only the stored form.

## Options

1. **An approval object of its own.** It holds the person, the session that granted it, the action, the object kind and the object stable ID, the grant time, the expiry and the end cause. Cost: one more object kind that the approval list shows, next to the approval rules.
2. **An approval rule of RFC 139 item 7 with an expiry.** The rule is restricted to one action and one object ID. Cost: a rule can match an action family and a namespace, so a check must refuse each wider form for an hours rule. A bug in that check widens the approval.

## Proposal

Option 1.

1. An hours approval is an object of its own, with the fields above. It has no field for an action family, a namespace-wide match or a pattern. A wider match cannot be stored.
2. The match compares the action and the object stable ID for equality. A rename of the object keeps the match. A deleted and recreated object has a new ID, so the approval does not match it.
3. The expiry is the grant time plus N hours. The server computes it at the grant and stores it. No call changes it.
4. A check at each use reads the object, the expiry and the end causes in one transaction. An unknown action, object kind or state denies the step, with the code `approval-unavailable` (RFC 139 item 9), and writes a denial entry.
5. The end transaction sets the end cause and disables the object. The audit entries are those of ADR 402 decision 3.
6. The agent block of each step names the object in `approvalID` (ADR 402 decision 5).
7. The approval list and `GET` on an approval show the object, with its action, object ID and expiry.

## Open questions

1. **The stored form.** Options 1 and 2 above. Recommendation: option 1. Its shape cannot hold a match wider than the owner's words, so no check has to keep it narrow.

ADR 402 gives this choice to the design. The PM takes no provisional answer on security semantics, so the lead runs rev2 on this text before an ADR.

## ADR check

Read: `docs/adr/INDEX.md`, ADR 402 decisions 1, 3, 5 and 7, RFC 139 items 7, 9, 19 and 21, ADR 362 and ADR 380 decision 2. Both options keep the words of ADR 402 decision 3. The first proposal's "action family" and "unit stable ID" conflict with those words, and this RFC drops them.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). An hours approval belongs to the installation of the person, as a session and an approval do (RFC 139). No check waits for another installation.

## Outcome

Empty until the RFC is accepted or dropped.
