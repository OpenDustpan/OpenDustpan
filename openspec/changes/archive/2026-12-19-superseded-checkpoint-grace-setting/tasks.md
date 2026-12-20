## 1. Setting

- [x] 1.1 Give the key, the bounds, the parse and the reduces-security rule in `pkg/stack`, and declare `stack.supersededGraceMinutes` (60 to 10080, default 60, live) in `pkg/dustpan`, with a hostile table for each layer.
- [x] 1.2 Register it in the settings of the server.

## 2. Sweep

- [x] 2.1 Read the grace at each run through `UpdatesConfig.SupersededGrace`.
- [x] 2.2 Refuse a failed read and a grace outside the bounds before any mark is read, with a defense-in-depth comment and a hostile table.
- [x] 2.3 Keep a mark that is younger than the grace of the setting, and delete it after.

## 3. User path

- [x] 3.1 Guide page `docs/guides/superseded-checkpoint-grace.md` and a row in `docs/reference/settings-api.md`.
- [x] 3.2 e2e step `TestSupersededGraceSetting` on both stores.
- [x] 3.3 Mutation check for each guard, in the pull request.
