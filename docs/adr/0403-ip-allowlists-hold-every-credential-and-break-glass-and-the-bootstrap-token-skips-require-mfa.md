# 403. IP allowlists hold for every credential and for break-glass, and the bootstrap token skips "require MFA"

Status: accepted · 2026-12-05. Records the decisions of the project owner of 5 December 2026 on RFC 21, batch 1, as the lead relayed

Changes:

- Changes ADR 55 decision 8: each list applies to every credential, not only to console sign-in and access tokens. A request must pass each list that is on.
- Extends ADR 70 decision 24: the guard of two working paths does not count an IP allowlist as a block. It does not check network reach.

## Context

[RFC 21](../rfc/0021-directory-sync-and-sign-in.md) left three questions open on IP allowlists:

- ADR 55, "Not decided here": "How lists at more than one scope combine. For example, must a request pass both the list of its namespace and the list of its token?"
- ADR 55 decision 8 applies each list to console sign-in and to requests with an access token. Other credentials exist. These are a console session, an exchanged workload token (ADR 54), a SCIM token, a job token and a runner token. RFC 21 question O5 asks if the lists apply to them too.
- ADR 70 decision 24 counts only a break-glass account that is "not blocked by a policy". RFC 21 question O6 asks if the installation list applies to break-glass accounts. ADR 223 decision 7 puts break-glass accounts outside the access limits. It does not put them outside the IP allowlists.

The PM sent these three questions to the owner as RFC 21 batch 1, with a recommendation for each. The batch also asked question O12, on "require MFA" and the bootstrap admin token. ADR 285 decision 21 (owner, 2026-10-31) already answers O12. On 5 December 2026 the owner accepted each recommendation, as the lead relayed.

ADR 398 (owner, 2026-12-05) already refuses a write of the installation list that does not hold the address of the caller. So an administrator cannot lock out the session that writes the list.

## Decision

1. **Any deny wins (owner, 2026-12-05).** A request must pass each list that is on and that applies to it. These are the installation list, the list of its namespace and the list of its token. When one list denies the address, the server denies the request. One more list can only narrow access. A list never widens the access that another list gives. A list that the server cannot read, or a request with no client address, is a deny, with an audit entry.
2. **Every credential (owner, 2026-12-05).** When the feature is on, the lists apply to every credential of a principal. These include a console session and a console sign-in, an access token and an exchanged token. They also include a SCIM token, a job token, a runner token and the bootstrap admin token. A credential kind that a later change adds is in the lists too, unless an ADR says otherwise.
3. **Break-glass accounts obey the installation list (owner, 2026-12-05).** A break-glass sign-in or session can come from an address outside the installation list. It gets the same refusal as any other request. The way out of such a lockout is the host recovery of ADR 245, or a break-glass person inside the list.
4. **The guard of two paths ignores network reach (owner, 2026-12-05).** For ADR 70 decision 24, an IP allowlist is not a "block by a policy". The guard does not read the lists. So an installation can pass the guard while no break-glass account can reach the server. This occurs when each break-glass person is outside the installation list. The guide for break-glass accounts says so. The guide for IP allowlists says so too.
5. **Bootstrap token and "require MFA" (owner, 2026-12-05).** On 5 December 2026 the owner kept the rule of ADR 285 decision 21. Its words: "The bootstrap admin token stays outside the setting (RFC 21 O12)." The exemption is from "require MFA" only. The IP allowlists apply to the bootstrap admin token (decision 2).

## Benchmarks

Designed against these, as a comparison only, never a compliance claim:

- AWS IAM policy evaluation: an explicit deny in any policy overrides each allow (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_evaluation-logic.html). Decision 1.
- GitHub Enterprise Cloud applies the enterprise list and the organization list both. Its list covers personal access tokens, SSH keys and GitHub App tokens (https://docs.github.com/en/enterprise-cloud@latest/organizations/keeping-your-organization-secure/managing-security-settings-for-your-organization/managing-allowed-ip-addresses-for-your-organization). Decisions 1 and 2.
- AWS `aws:SourceIp` applies to each signed request. Decision 2.
- Google Cloud VPC Service Controls apply to each identity. Recovery goes through a separate path (https://cloud.google.com/vpc-service-controls/docs/overview). Decisions 3 and 4.
- HashiCorp Vault root tokens: the operator makes one from unseal or recovery keys, with no MFA step (https://developer.hashicorp.com/vault/docs/concepts/tokens#root-tokens). Decision 5.

## Consequences

- RFC 21 records these answers in its "Outcome" section. This ADR closes questions O5 and O6 and the combine question. ADR 285 decision 21 answers O12.
- The ip-allowlists spec keeps its requirement "Deny when any list denies". The installation list check stays before the credential check, so it holds for each credential.
- The OpenSpec changes on IP allowlists, break-glass accounts and MFA cite this ADR in their ADR check. A change that guards the floor of two working paths does not guard a write of an IP allowlist.
- An inbound forge webhook carries no credential of a principal. It keeps its signature checks (ADR 271), and this ADR does not change it.
- The guide for IP allowlists tells the administrator what to do before the feature goes on. The administrator puts the networks of runners, SCIM clients and workloads in the lists.
- The bootstrap admin token keeps its own controls. These are one use, an audit entry for each use, and the retire step of ADR 53 decision 9.
- The namespace gate on main exempts the bootstrap admin token by default. The change that implements decision 2 removes that exemption.

## Changelog

- 2026-12-05, consequence item (ADR 365): the "Consequences" section gets the
  item on the namespace gate and the bootstrap admin token. No word of a
  decision changes. The item records the state of the code on main: the
  namespace gate exempts the bootstrap admin token unless its option includes
  it. Decision 2 (owner) puts the bootstrap admin token in the lists.
