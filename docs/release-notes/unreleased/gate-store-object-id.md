### Gate stores must identify the target of a keyed write

If you implement `gate.Store` or `gate.ScopeReader`, add `ObjectID`.
Return the stable ID of the unit or collection, `gate.ErrNotFound` if
the target is absent, and `gate.ErrInvalid` for other scope levels.
Implement `DeleteCollection` on your `gatetest.Lifecycle` fixture so
the store tests can check what happens when a name is reused.
