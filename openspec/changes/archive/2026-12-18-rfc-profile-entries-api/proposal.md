Issue: #1007.

Short form: an RFC only. No product code, no spec delta.

## Problem

**Persona: platform engineer.** A platform engineer wants a script to change
one value of a profile, for example one database password. Today the script
must read the whole document, edit the YAML, keep the comments and the order
of keys, and save the whole document again with `If-Match`. The first slice of
profiles had `/entries` routes for this. The review removed them, because no
ADR decides them. RFC 5, "Slice 1 deviations", says that they return only
after an RFC accepts them.

## Evidence

- The route table of ADR 203 decision 12 has no `/entries` route.
- RFC 5, "Slice 1 deviations", last item.
- No ADR in `docs/adr/INDEX.md` decides an entry write. ADR 409 decides
  "ownership rule entries", which are another concept.
- A revision read on main answers `entries`, read only
  (`docs/reference/profiles-api.md`).

## Fix boundary

Add `docs/rfc/0147-profile-entries-api.md` with status `draft`, and its row
in `docs/rfc/README.md`. No code, no ADR, no spec.

## Check

`make docs-lint` passes.

## ADR check

- ADR 15: an open question goes in an RFC. This change writes an RFC and no
  ADR. Not owner-tagged.
- ADR 202 decisions 2 and 6, ADR 203 decision 12, ADR 209 decision 7 and
  ADR 210 decision 6: the RFC lists them as constraints and does not decide
  them again. The one option that weakens ADR 202 decision 2 (`If-Match` on
  one entry) says so and leaves it to the owner.

## Open questions

none

The questions below apply to this change only. Considered: (1) the shape of
the API: open, and recorded as the open questions of the RFC, which the owner
decides; (2) the RFC number: 147 is free on main and in the open pull
requests.
