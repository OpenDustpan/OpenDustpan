---
rfc: 162
title: A copied database and the blob store of the original
status: accepted
adr: 490
created: 2026-12-27
---

# RFC 162. A copied database and the blob store of the original

Status: accepted with changes in ADR 490. The options below describe the original proposal. Issue #6428. The change `blob-store-owner` has the design of option A.

## Problem

A person can start a server on a copy of a database and keep the blob store of
the original. A test server on a copy of the production database is an example.
Two tests on `main` show that the original then loses state:

- The start of an update on the copy deletes the checkpoints that the original
  saved after the copy. The copy has no row for them, so they look like garbage.
- The purge of a stack on the copy deletes the state of the same stack on the
  original. Both databases name these blobs.

ADR 281 decision 2 (owner) says that conditional writes are not required, so a
compare-and-swap in the blob store is not possible.

## Question

May the protection against a copied database depend on the store showing a new
object in its listing in less than 10 minutes?

ADR 281 decision 1 (owner) says: "Correctness never depends on a store
capability." It also says: "Only performance can depend on a store capability."
So a yes changes decision 1.

## Options

**A. The server deletes only while it owns the blob store.** The rule is below.
It covers both tests while the original runs. The dangerous store shows a server
its own objects at once and the objects of another server 10 minutes late. A
bucket that is a replica in another region could do this. The store check writes
and lists from one place, so it cannot find such a store. The guide names the
limit.

**B. As A, but only for a store that lists its own objects fast enough.** The
store check measures this. On a slower store, the server deletes nothing, and
garbage stays. B does not find the dangerous store of option A either.

**C. The sweeps delete only blobs that their own database recorded as replaced,
and count the others.** This needs no listing in time. It stops the loss at the
start of an update. These points stay or change:

- A purge on a copy still deletes state of the original. The server purges
  expired stacks and workspaces by itself, also one that the original restored
  after the copy.
- An expired pending state version has a row in the copy too. The original may
  have completed it after the copy. C needs its own rule for this case.
- It changes ADR 281 decision 2 (owner): "A blob that no committed row names is
  garbage, and a reaper deletes it".
- Of the blobs that the sweep of a stack finds, only a replaced checkpoint has a
  record today. The journal batches of an ended update have none, so each such
  update needs new records.

**D. No protection in the server.** The guide warns, as it does now.

## The rule of option A

1. **A server deletes a live blob only while it owns the blob store.** The database holds a random token. The blob store holds an
   empty object with this token in its name, the owner marker. Before a delete,
   the server reads both. When the store has no marker of this database, or has
   the marker of another database, the server deletes nothing.
2. **The token changes every 10 minutes.** The database keeps
   each token that it made. An older copy of the database does not know the new
   token.
3. **A server waits before its first delete.** After its
   start, a process deletes nothing until its database changed the token and 30
   minutes passed with no unknown marker. In this time, another live server finds
   the new marker and puts its own.
4. **When two databases use one store, both stop their deletes.** Neither can know which one is the original. An administrator
   ends this on one of them with one action. The audit log records it.
5. **Only deletes stop.** Reads, writes, updates and applies
   continue. A delete that the rule refuses stays pending, and no answer reports
   it as done.
6. **The rule sits in the store that the server gives to its services.** A service gets no store without the check, so a new caller
   cannot forget it. A Go program that builds one service from the SDK with its
   own store has no check.

What it does not solve:

- **The original is stopped.** When it is stopped for about 30 minutes or more
  while the copy runs, the copy sees no other server and becomes the owner.
- **A clone of a running machine.** It has the memory of the wait, and can delete
  until the original changes its token.
- **A store that lists a new object very late.** The rule needs a listing that
  shows a new marker in less than 10 minutes.
- **The backup target.** It has no owner check yet.

## Proposal

The author proposes A. Without the rule, a copy deletes state of the original on
each store. C can come first or together with A.

## Decided by

The project owner.

## Answer of 1 January 2027

No. The project owner rejected a listing deadline as a condition of safe deletion. Keep A as a way to detect conflicts. Require independent storage authority and fence the former deployment before takeover. B cannot detect asymmetric views. C alone misses shared purges and pending versions. D leaves both losses possible. ADR 490 gives the release tests.
