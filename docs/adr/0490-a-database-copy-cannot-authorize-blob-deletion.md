# 490. A database copy cannot authorize blob deletion

Status: accepted · 2027-01-01. Decided by the project owner on 1 January 2027.

Changes:

- Extends ADR 281 decisions 1, 2 and 11: require independent authority at the store before deletion.

## Context

An operator starts a test server on a copy of the production database.
It can delete a newer checkpoint as garbage or purge state that both
databases name. RFC 162 describes both losses. Even a perfect listing
cannot show a server that stopped. After 30 minutes the copy can pass
the proposed wait alone. A running clone can inherit the wait itself.

## Decision

1. Keep the database fence, live reference checks, attempt deadline,
   grace period and backup pins. No listing deadline applies. A foreign
   marker or a failed check stops deletion. Neither a quiet listing nor
   a wait gives authority.
2. Give each independent installation its own storage target and
   credentials. Replicas of one live database can share them. Keep the
   binding outside the database. A test copy gets at most read access
   to production and writes to separate storage. Protect replacement
   and lifecycle rules too. Use separate mounts and users for files.
3. Enforce the rule at the store for single and batch deletion, purge,
   expiry, rollback and cleanup. Keep refused work pending. Report the
   reason, count, bytes and oldest age. Warn before capacity or retention
   limits. Check the live references and backup pins again at retry.
4. Before takeover, fence the former deployment at the storage or
   credential layer. Check the target and binding, show the backlog
   and require the installation right and a reason. Check for changes
   at commit. Record the actor and evidence. A stale request fails.
5. Without an independent authority or physical separation, provide
   read-only recovery. A local check cannot distinguish two machines
   with the same database, memory, credentials and rights. A separate
   backup target needs its own protection.

## Consequences

The operator must provision the storage boundary. Embedder tests must
exercise it too. Test both losses with production online and offline,
asymmetric listings, pending uploads, restart, takeover and a restore.
Test both SQL stores, a directory and an S3-compatible store. Check a
production export and normal cleanup by replicas of one database.

[Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html)
offers strong consistency. Other stores can differ.
[Elasticsearch](https://www.elastic.co/docs/deploy-manage/tools/snapshot-and-restore/self-managed)
gives one cluster write access to a snapshot repository.
[GDPR Article 32](https://eur-lex.europa.eu/eli/reg/2016/679/oj/eng)
addresses integrity, recovery and testing for personal data.
[DORA Article 12(3)](https://eur-lex.europa.eu/eli/reg/2022/2554/oj/eng)
requires physical and logical separation for financial entities in scope
that restore backup data on their own systems. A prefix alone cannot
prove physical separation.
