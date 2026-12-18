## 1. Denial entry and missing cases

- [x] 1.1 Write one denial entry in the SQLite store for a fence that names another live namespace. Removal test: `TestNotificationFenceDenialEntryOfAnotherName` fails.
- [x] 1.2 Add `TestAppendNotificationsKeysTheScopeByID` on both stores. Removal test: it fails when the scope check compares the whole scope.
- [x] 1.3 Add the staged cases "a notification whose scope is the name of a live namespace" and "a subscription whose scope is the name of a live namespace" on both stores. Removal test: they fail when the staged scope check accepts a namespace name.
