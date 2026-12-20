# 420. Purpose keys: a key for one purpose can come from a key version

Status: accepted · 2026-12-16. Records the decision of the project owner of 16 December 2026. The signed download URL of a Pulumi plugin gets its key from the session key ring. The rule of ADR 217 and ADR 297 changes to allow it, with the limits below.

Changed by:

- ADR 426 extends decision 4: the catalog gets the row `opendustpan registry-file-url v1`.

Changes:

- Changes ADR 217 decision 1: "The server never derives one key from another key" now applies to key versions. A purpose key under this ADR can come from a key version.
- Changes ADR 297 decision 10: the session key ring can give a purpose key of a session key version. The raw bytes of a version still never leave the ring.
- Extends ADR 151 decision 1: an item key stays random. A stream key is a purpose key of the item key.

## Context

Four ADRs say that a key does not come from another key:

- ADR 151 decision 1: the item key is random, and "the server never derives
  it from another key".
- ADR 217 decision 1: "The server never derives one key from another key."
- ADR 297 decision 10: "No key comes from another key, as ADR 217 says."
- ADR 60 decision 18: the server never derives the signing key of audit
  checkpoints from the key-encryption key.

Only ADR 151 gives the reason. Its context says: "A shredded key makes each
copy of its ciphertext useless, also copies that the server cannot reach.
This is true only when no copy of the key survives, and when no other key
opens the ciphertext. A key derived from the data key of the unit fails this
test: each backup holds that data key." ADR 217 adds two more needs:
a customer revokes access with the wrap of a customer key, and each key
version rotates on its own. A key that the server can compute from a parent
key that lives longer escapes all three: a shred of the key leaves the
parent, a revoke of the wrap leaves the parent, and a rotation of the key
leaves the parent.

The words of ADR 217 and ADR 297 are wider than this reason. The code on
main already derives a key in one place: `pkg/secret/stream.go` makes the
key of each sealed stream with HKDF-SHA-256 from an item key or a data key,
a random salt and the label `opendustpan/stream-key/v1`. ADR 151 decision 7 accepts this
for the item key: "each stream key derives from the item key. A shred of the
item key then also makes every stream key unrecoverable." The stream key
passes the test of ADR 151, because it ends with its parent.

The signed download URL of a private Pulumi plugin (the OpenSpec change
`pulumi-plugin-signed-url`) needs a MAC key that every replica holds, that
rotates, and that ends early when an administrator ends all sessions. The
owner chose the session key ring of ADR 297 as its source, over a second
random key with its own table, rotation routes and port. The words of ADR 217
and ADR 297 forbid this choice, so this ADR changes them.

Each rule below keeps the reason of ADR 151 and ADR 217. The server can derive a
purpose key only where its life ends no later than the life of its parent.

## Decision

1. **Two kinds of key (owner).**
   - A **key version** is a key that the server stores, wraps, rotates,
     retires, destroys or shreds, or that a backup or a person can hold. The
     key-encryption key, each customer key, each namespace key version, each
     data key, each item key, each session key version and the signing key
     of audit checkpoints are key versions.
   - A **purpose key** is a key that the server computes in memory from
     one key version for one purpose, and uses for that purpose only.
2. **A key version is always random (owner).** A key version is 256 random
   bits, or the key that its own source gives (a key file, a KMS). The server
   never derives a key version from another key. ADR 151 decision 1, ADR 217
   decision 1, ADR 297 decision 10 and ADR 60 decision 18 apply to each key
   version without change.
3. **The limits of a purpose key (owner).** The server can derive a purpose
   key only when all of these are true:
   1. **One parent, one function.** It comes from exactly one key version,
      with HKDF-SHA-256 (`crypto/hkdf` of the Go standard library). A salt is
      optional. A random salt for each use is allowed, as for stream keys.
   2. **A fixed label.** The HKDF info is one purpose label. The label is a
      constant in code, from a closed set, and it ends with a version
      (`v1`). Each purpose has its own label. No label comes from input or
      from configuration, and no two purposes share a label.
   3. **It ends with its parent.** A retire, destroy or shred of the parent
      makes the purpose key and each value made with it useless, with no
      other step. Nothing that the purpose key made stays valid longer than
      its parent stays usable.
   4. **It is never stored.** The server never writes a purpose key to SQL,
      a blob, a backup, a file, a log, an audit entry, an error, a metric or
      an API answer. It computes the key again when it needs it.
   5. **The parent stays with its owner.** The code that holds the raw
      bytes of the parent (the sealer, the session key ring) computes the
      purpose key. The raw bytes of the parent never leave that code to
      make a purpose key. The purpose key goes to its user in an unexported
      type that gives an operation (a MAC, an AEAD), not the bytes, where
      the language allows it.
   6. **Each value names its parent and its purpose.** A token or a
      ciphertext made with a purpose key names the ID of the parent version
      when the parent can rotate. The MAC input or the associated data
      holds the purpose label. So a value of one purpose never verifies as a
      value of another purpose, and never as a value that the parent itself
      sealed. A token of a purpose has a prefix that differs from the prefix
      of each other token of the same parent.
   7. **Not for a key that must stand alone.** A key that must rotate, be
      revoked, be wrapped by a customer key or be shredded without its
      parent is a key version, never a purpose key.
4. **The catalog of purpose keys (owner).** The purpose keys today:

   | Purpose label | Parent | Salt | Use |
   | --- | --- | --- | --- |
   | `opendustpan/stream-key/v1` | the item key of a history item (`pkg/secret/itemsealer.go`), or the data key of a scope (`Service.SealStream`, for example a sweep report) | random, for each stream | AES-256-GCM of each chunk of a sealed stream |
   | `opendustpan plugin-download-url v1` | the session key version that seals now (verify: any version that is not retired) | none | HMAC-SHA-256 of a signed plugin download URL |

   A change that adds a purpose key adds a row to this catalog with a new
   ADR, and names the label, the parent, the salt and the use in its design.
   The two existing labels keep their spelling, because changing a label
   changes each key.
5. **The session key ring gives purpose keys (owner).** This changes ADR 297
   decision 10:
   - The ring gives a purpose key through a port (`session.PurposeKeys`):
     the key of the version that seals now, with its ID, or the key of a
     named version that is not retired. The port refuses an unknown purpose
     label and a retired version. It never returns the raw bytes of a
     version.
   - "Only the sealer opens a version" becomes "only the ring code reads the
     raw bytes of a version". The ring code seals cookies and derives
     purpose keys. Nothing else reads the bytes.
   - The rotation rules of ADR 297 decision 11 apply to each purpose key
     with no change. A new version makes new values from its `SealsFrom`
     time, and earlier values stay valid until their version retires. A
     retire of each version (`retireAll`) ends each value of each purpose
     within one reload interval (1 minute), as it ends each session.
   - A backup holds no session key version, and a restore makes a new ring.
     So a restore ends each value of each purpose of the ring, as it ends
     each session.
   - The seal budget of ADR 297 decision 9 counts the AEAD seals of cookies.
     A MAC with a purpose key uses no nonce and does not count. A purpose
     that seals with a nonce-based AEAD gets its own count and its own limit
     in its design.
   - A value of a purpose of the ring is valid for a shorter time than the
     time between the last seal of a version and its retirement. So a
     normal rotation never ends a valid value early. A retire of each
     version ends it early, and the docs of the purpose say so.
6. **Tests (owner).** Each purpose key has hostile tests:
   - A value of the purpose does not verify as a value of each other
     purpose of the same parent, and a value of each other purpose, and of
     the parent itself, does not verify as a value of the purpose.
   - A value made with a retired, destroyed or shredded parent does not
     verify.
   - The code refuses an unknown purpose label, a label from input and an
     unknown parent ID.
   - A test shows that no exported type or method gives the raw bytes of
     the parent or of the purpose key.
   Each refusal of a verify writes an audit entry as the security rules
   require.
7. **Docs (owner).** The security model page lists the purpose keys, their
   parents and what ends them. The glossary has the term "Purpose key".

## Consequences

- The plugin download URL needs no table, no rotation route and no port
  of its own. Its keys rotate with the session keys.
- A retire of each session key version ends each signed plugin download URL
  that is valid at that time. The plugin install then needs a new discovery
  answer: the CLI asks again at the next install. The docs of the plugin
  registry say this.
- A leak of a session key version also gives the plugin download URL key of
  that version. Such a leak already lets an attacker make a console
  session for any person, so the leak of the URL key adds less risk than the
  leak itself. A leak of a plugin download URL key does not give the session
  key version, because HKDF is one-way.
- The stream keys of `pkg/secret/stream.go` now have a rule in an ADR, in
  place of an exception that no ADR named.
- A later purpose key needs a new ADR, so each key that the server derives
  stays in one catalog that a person can read.
- The item key stays random. A shred of an item key still ends each copy of
  its content, also in backups.
