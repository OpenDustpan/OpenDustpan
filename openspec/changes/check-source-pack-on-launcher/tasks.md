## 1. The pack reader (`pkg/source/gitpack`)

- [ ] 1.1 Add the package with `Read`, `Pack.Size` and `Pack.Open`, as the Contract of `design.md` gives them, and `pkg/source/gitpack/leak_test.go`. Check: `TestReadFromGit` reads packs that `git pack-objects` makes, in SHA-1 and SHA-256, with offset deltas and with reference deltas, and every object equals the answer of `git cat-file`.
- [ ] 1.2 SECURITY. The header, the count, the entry reader and the trailer. Test: `TestHostilePack`, one row for each refusal. Removal tests: remove a check, and its row fails. Denial entry: none, as `design.md` says under "Layers".
- [ ] 1.3 SECURITY. The delta reader. Test: `TestHostileDelta`. Removal tests as 1.2. Denial entry: none, as 1.2.
- [ ] 1.4 SECURITY. The limits. Tests: `TestInflatedLimit`, `TestObjectLimit` and `TestDeltaLimit`, each at the limit and one above it. Denial entry: none, as 1.2.
- [ ] 1.5 SECURITY. The fuzz target `FuzzRead`: no input makes a panic, and each object of an accepted pack has the ID of its content.

## 2. The checkout (`pkg/launcher/checkout`)

- [ ] 2.1 Add the package with `Write` and `DefaultLimits`, and `pkg/launcher/checkout/leak_test.go`. Check: `TestWriteFromGit` writes a commit of a real repository with nested directories, an executable file, a symbolic link, an empty file and a gitlink, in SHA-1 and SHA-256, and the result equals the checkout of git with no `.git`.
- [ ] 2.2 SECURITY. The hash and the size of the pack. Test: `TestHostilePackHash`. Removal test: remove the compare, and the test fails. Denial entry: none, as 1.2.
- [ ] 2.3 SECURITY. The commit and the objects that it reaches. Test: `TestMissingObject`: the commit, a tree or a blob is not in the pack, or the ID names an object of another type; no file is written. Denial entry: none, as 1.2.
- [ ] 2.4 SECURITY. The tree reader. Test: `TestHostileTree`: the names ``, `.`, `..`, `.git`, `.GIT`, `.git` with a character that a file system can ignore, `git~1`, a name with `/`, a double name and an unknown mode; no file is written. Denial entry: none, as 1.2.
- [ ] 2.5 SECURITY. The walk limits. Test: `TestWalkLimits`: a tree that names itself many times through few objects, the entry limit, the byte limit and the path length, each at the limit and one above it. Denial entry: none, as 1.2.
- [ ] 2.6 SECURITY. The link rule. Test: `TestHostileLink`: an absolute target, a target above the directory, `..` after a name, a chain of links that leaves the directory only together, an empty target and a target with a NUL byte. Denial entry: none, as 1.2.
- [ ] 2.7 SECURITY. The write layer. Test: `TestWriteLayer` gives a plan with a hostile path or with two equal names straight to the writer, as if the checks before it failed: nothing is written outside the directory, and no file is replaced. A directory that is not empty is refused. Denial entry: none, as 1.2.
- [ ] 2.8 Confirm `make check`. Check: zero findings. Confirmed by: CI.
