---
rfc: 149
title: A rotation of signing keys and the subscriptions
status: accepted
created: 2026-12-22
adr: 444
---

# RFC 149. A rotation of signing keys and the subscriptions

Status: accepted. The owner accepted option A on 2026-12-22.
[ADR 444](../adr/0444-a-change-of-only-the-signing-keys-keeps-the-subscriptions-active.md) records the decision.

## Problem

Two accepted decisions about webhook destinations disagree.

- ADR 145 decision 22: to rotate, "a person adds a second secret, moves the
  receiver to it, and then deletes the first. During the change, each delivery
  carries both signatures, so the receiver refuses no delivery."
- ADR 149 decision 12: "a change of the kind, the target or the secrets of a
  sink makes a new destination that the creators of its subscriptions did not
  approve." The store then suspends each active subscription of the sink and
  skips each pending delivery. "A change of only the name of a sink suspends
  and skips nothing."

A signing key is a secret of the sink. So with decision 12 as it is, the add
and the delete of a key each suspend every subscription. The notifications that
arrive before a person resumes them are lost.

## Options

### Option A: a signing key is not the place (proposed)

A change of only the signing keys of a webhook suspends and skips nothing. A
new URL, a new host, and for a chat destination a new access token, suspend and
skip as before.

- The reason of decision 12 is the place: "A delivery routed to the old place is
  never sent to the new one." The key does not name a place. It proves to the
  receiver who sent the request.
- An access token of a chat platform names the account that gets the message, so
  it stays a part of the place.
- Risk: a person with `namespace:manage-notifications` adds a key without a new
  approval of the subscription creators. That person learns the new key and can
  sign requests to the receiver, but only after the receiver gets the key. No
  message goes to another place. The audit log names the person and the key ID.

### Option B: keep decision 12

Each step of a rotation suspends the subscriptions, and a person resumes each
one after each step. The person who resumes becomes the creator of the
subscription. Pending deliveries are skipped.

- No change of the rule.
- ADR 145 decision 22 is then not true: messages are lost in each rotation, and
  people avoid the rotation.

## Proposal

Option A. A new ADR changes ADR 149 decision 12: "the secrets of a sink" becomes
"the URL of a sink, or the access token of a chat sink".

## Open questions

None. ADR 444 records the answer.
