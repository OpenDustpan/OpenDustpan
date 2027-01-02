# 491. SCIM termination and protected links

Status: accepted · 2027-01-01. Decided by the project owner on 1 January 2027.

Changes:

- Changes ADR 55 decision 9: SCIM checks authority and the last administrator before it disables a person.
- Changes ADR 70 decisions 19 and 22: a protected link needs approval. A refused termination needs immediate escalation.

## Context

A site administrator needs the next CLI or API call of a person who left
to fail. A stolen SCIM token must not give its holder control of an
administrator by name. RFC 21 covers directory sync. The owner chose
option A with escalation for a pending link. Option B gives control
before approval. Option C refuses the link and can lose the event.

## Decision

1. Check the connection, provider, immutable subject and principal ID
   before provisioning. Never match by email or user name alone.
   Test the pairing with a real provider before claiming support.
   Apply ADR 470 to protected groups and ADR 479 to provider trust.
   Approval of a link gives no trust to a group.
2. On an established link, apply a termination at once, even after
   the person gains protected rights. Disable the person, invalidate
   sessions, stop access through personal tokens, end memberships of
   that source and write the audit entry in one transaction. Follow
   ADR 388 for service tokens. Keep the separate choice in ADR 55
   about permanent token revocation.
3. For an existing protected person, require independent approval
   before the provider gains control. Until then, grant no rights.
   Retain a termination and alert at once. Check identity and reach
   again at commit. Apply a waiting termination with the approval.
   An independent administrator can also disable the person directly
   or reject a false match with evidence. Forbid self-approval.
4. Keep the transaction guard for the last site administrator and
   the last lasting one. Return 409, report the remaining access and
   page the site administrators. Require urgent replacement and retry
   automatically when a replacement can sign in. Test independent
   recovery access before enabling sync and after recovery.
5. Keep break-glass and temporary administrators separate. Refuse
   conversion of a linked identity. For a legacy conflict, stop
   automated writes to the recovery principal and alert immediately.
   Remove ordinary access and rotate exposed recovery credentials.
   Keep the last enabled break-glass guard of ADR 306.
6. Assign a responder to each unapplied termination. Record the event,
   current access, age, retries and time of removal. Preserve the queue
   across restarts and restores. Escalate an alert without an answer
   to a second responder. The target of 15 minutes applies to the
   answer, never to continued access. A later enable request cannot
   remove the incident or undo an independent disable.
7. Follow ADR 461 for an online restore. Preserve known revocations.
   Stop the swap if the required live comparison fails. Quarantine
   uncertain access. Revoke old SCIM tokens, suspend the connections
   and report the gap. Check trust and mappings before reconciliation.
   Require a full sync or independent evidence before release. A read
   or a missing incremental update proves nothing. Use isolated recovery
   after total loss.

## Consequences

The site administrator must approve links before offboarding and keep an
independent path to disable a person. Pending access is a security incident.
Do not report successful removal while a token still works. Test the next
request of a developer and of an agent. Limit the view of a namespace
administrator to the membership changes in that namespace.

[RFC 7643 section 3.1](https://www.rfc-editor.org/rfc/rfc7643.html#section-3.1)
scopes the external ID to the provisioning domain.
[Okta](https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/)
distinguishes suspension from deactivation. Test both.
[Microsoft](https://learn.microsoft.com/en-us/entra/identity/role-based-access-control/security-emergency-access)
recommends at least two emergency access accounts.
[NIST SP 800-63C-4](https://pages.nist.gov/800-63-4/sp800-63c.html)
connects the signal to the trust agreement.
[Article 21 of Regulation (EU) 2024/1774](https://eur-lex.europa.eu/eli/reg_del/2024/1774/oj/eng)
requires withdrawal without undue delay for financial entities in scope.
[PCI DSS 8.2.5](https://www.pcisecuritystandards.org/documents/PCI-DSS-v4-0-SAQ-C.pdf#page=38)
requires immediate revocation where it applies. An alert alone cannot
meet that requirement. A blocked removal needs immediate intervention.
