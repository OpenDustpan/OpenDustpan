## Structure

The list moves to `internal/reducingroute`. The Go visibility rule makes the SDK unable to export it again: a `pkg/` package cannot re-export a type of an `internal/` package to a module outside this one. `make sdksurface` checks the public surface.

A guard stays for the converse direction: `TestControlPathWritesAreOnTheList` in `internal/api/server/revocations_test.go`. No structure can tie a store transaction to a route entry, because the store does not know the route. The mutation check: remove an entry from the list, and the test fails.

## Contract

- `package reducingroute`
- `type Route struct { Method string; Pattern string; Actions []string; Kind string }`
- `func Routes() []Route`: a new slice each call. No error.
