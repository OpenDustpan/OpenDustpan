---
rfc: 142
title: The match and the stored form of an hours approval
status: accepted
created: 2026-12-05
---

# RFC 142. The match and the stored form of an hours approval

Status: accepted. [ADR 442](../adr/0442-an-hours-approval-is-an-object-of-its-own.md) records the decisions. See "Outcome". This RFC edits no ADR. It is security text: it decides what an approval of Dusty allows. RFC 139 is accepted (ADR 402), so this question gets a new RFC.

## Problem

ADR 402 decision 3 (owner) adds the scope "allow for N hours" to the approvals of Dusty. Its words on the match:

> It matches the same action on the same object, by the stable ID of the object (ADR 362). It does not match another object of the namespace. The server stores the action and the object ID with the approval. (owner, 2026-12-05)

Its bounds: N is a whole number from 1 to 24 under the administrator cap. A value out of bounds is refused, never clamped. The scope is off for `operate` by default. The end of the session does not end it. It ends at the grant time plus N hours, at a revoke, or when an administrator disables the person, Dusty or the grant of the namespace. It is never renewed. Its words on the audit entries:

> The grant writes one audit entry. The entry holds the scope `hours`, N, the expiry time and the approval ID. Each action under it carries that approval ID. The "why" answer names the approval, its scope, its holder, its expiry time and its creator. The expiry writes an entry, and a revocation writes an entry.

ADR 402 decision 3 has no separate audit entry for each use. Each action carries the approval ID in its own entry. This RFC proposes a separate use entry (Proposal item 6).

ADR 402 "Consequences" leaves one item open: "The design of each change can keep an hours approval as an approval rule of item 7 or as an approval object of its own. Both forms hold the same fields and the same audit entries."

The changes `dusty-run-names-delegation` and `revoke-stops-work` need one answer (`revoke-stops-work` question 6).

## A conflict with the first proposal

A first proposal said: "its own approval object, matching action family + unit stable ID, with an expiry". Two parts of it conflict with the owner's words:

- **Action family.** ADR 402 decision 3 says "the same action". An action family (RFC 139 item 7) holds many actions. A match on the family allows actions that the person did not see. This RFC does not offer it.
- **Unit stable ID.** ADR 402 decision 3 says "the same object". A unit is one kind of object. A match on the unit ID only does not cover an approval on another object, for example a change order or a namespace setting. This RFC uses the object stable ID.

So the open question is only the stored form.

## Options

1. **An approval object of its own.** It holds the fields of Proposal item 1. Cost: one more object kind that the approval list shows, next to the approval rules.
2. **An approval rule of RFC 139 item 7 with an expiry.** The rule is restricted to one action and one object ID. Cost: a rule can match an action family and a namespace, so a check must refuse each wider form for an hours rule. A bug in that check widens the approval.

## Proposal

Option 1.

1. An hours approval is an object of its own. It stores these fields, and only these:
   - the approval stable ID (ADR 362);
   - the creator: always the person who answered the request. The server sets it from the authenticated session of that person. It never sets another principal as the creator;
   - the holder: the stable ID of the person principal;
   - the stable ID of the agent principal (Dusty);
   - the stable ID of the namespace;
   - the action, the object kind and the object stable ID;
   - the scope `hours` and N;
   - the stable ID of the namespace grant that the approval uses (ADR 402 decision 3);
   - the session that granted it and the grant time;
   - the expiry time;
   - the end cause, the end time and the end actor. These are empty until the approval ends.

   It has no field for an action family, a namespace-wide match or a pattern. A wider match cannot be stored.
2. The grant refuses each request outside the bounds of ADR 402 decision 3:
   - N is not a whole number;
   - N is less than 1;
   - N is more than 24;
   - N is above the administrator cap;
   - the scope is off for the action family;
   - the action family is `operate`, and the default (scope off) holds.

   Each refusal writes a denial entry with the error code and the value of N that the request sent. It stores no approval.
3. The match is equality on all six of these: the holder, the agent principal, the namespace, the action, the object kind and the object stable ID. A rename of the object keeps the match. A deleted and recreated object has a new ID, so the approval does not match it.
4. A mismatch on any one of the six values of item 3 is no match. The approval then has no effect on the step. An approval past its expiry, or with an end cause, also gives no match. Then the step goes to `ask`, never to `allow`. When nobody can answer the `ask`, the answer is `deny` with `approval-unavailable` (RFC 139 item 9).
5. A check at each use reads the object, the expiry and the end causes in one transaction. These deny the step: a read error, a timeout, an unknown action, an unknown object kind and an unknown state. The deny has the error code `approval-unavailable` (RFC 139 item 9) and writes a denial entry. The step does not go to `ask`. Reason: the check cannot tell a live approval from one that an administrator ended for a cause. An `ask` in that state can ask a person whom an administrator disabled. A deny fails closed, the entry shows the cause, and the person can try again.
6. Each use writes an audit entry with the approval ID, the action and the object stable ID. ADR 402 decision 3 has no such entry, so this RFC proposes it. The entry of the action also carries the approval ID, as ADR 402 decision 3 says.
7. The expiry is the grant time plus N hours. The server computes it at the grant and stores it. No call changes it.
8. The end transaction sets the end cause, the end time and the end actor, and disables the object. The audit entries are those of ADR 402 decision 3.
9. The agent block of each step names the object in `approvalID` (ADR 402 decision 5).
10. The approval list and `GET` on an approval show the object with all its fields.

## Open questions

1. **The stored form.** Options 1 and 2 above. Recommendation: option 1. Its shape cannot hold a match wider than the owner's words, so no check has to keep it narrow.
2. **An unknown state at the use check.** (a) Deny with `approval-unavailable` and a denial entry. (b) Go to `ask`, as RFC 139 item 9 does for a rule that the server cannot read. Recommendation: (a), for the reason in Proposal item 5. It fails closed.
3. **A separate use entry.** ADR 402 decision 3 has none. Recommendation: add it (Proposal item 6). It records each use of a standing approval next to the action entry.

ADR 402 gives question 1 to the design. The PM takes no provisional answer on security semantics, so the lead runs rev2 on this text before an ADR.

## ADR check

Read: `docs/adr/INDEX.md`, ADR 402 decisions 1, 3, 5, 7 and 8, RFC 139 items 7, 9, 19 and 21, ADR 362 and ADR 380 decision 2. Both options keep the words of ADR 402 decision 3. The first proposal's "action family" and "unit stable ID" conflict with those words, and this RFC drops them. Proposal item 2 refuses what ADR 402 decision 3 refuses, and never clamps. Proposal item 6 adds an entry to the entries of ADR 402 decision 3 and removes none. Open questions 2 and 3 go to the owner.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). An hours approval belongs to the installation of the person, as a session and an approval do (RFC 139). No check waits for another installation.

## Outcome

The owner answered the open questions on 2026-12-19. The owner: "Yeah, I
think it sounds good to me."

1. The stored form: option 1.
2. An unknown state at the use check: (a). Deny with `approval-unavailable`
   and a denial entry.
3. A separate use entry: add it, as Proposal item 6 says.

[ADR 442](../adr/0442-an-hours-approval-is-an-object-of-its-own.md) records these answers. The lead
directed it on 2026-12-22.
