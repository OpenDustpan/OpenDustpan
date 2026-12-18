## Contract

`ApplyPut` reads `SourceLive(source)` after the limit check and before the loop check, for a follows trigger only. A false answer gives `trigger.ErrUnitGone`. A failed read refuses the save.

## Layers

A save and a delete of one namespace take the namespace row `FOR UPDATE` first on PostgreSQL. SQLite has one writer. So the save sees the inventory as the last delete left it. A normal delete refuses a source that has followers, so one of two things happens for each pair of calls: the delete is refused and the save is stored, or the delete is done and the save is refused.

The check does not rely on the manager, which finds the source before the write, or on the follower count of the delete. The unit test `refuses a source that a delete removed and writes nothing` fails when the check is removed. The conformance case and `CheckFollowerPutDeleteRace` fail too.
