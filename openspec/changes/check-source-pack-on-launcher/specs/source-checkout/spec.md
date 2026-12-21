## ADDED Requirements

### Requirement: Every object of a pack is checked against its ID

The launcher SHALL read a git pack of version 2 or 3 in the object format SHA-1 or SHA-256. It SHALL compute the ID of each object from its content, after the resolution of each delta, and SHALL give an object only by that ID. It SHALL refuse a pack that breaks the format, a delta whose base is not in the pack, and data after the last object.

#### Scenario: A pack that git made
- **WHEN** the launcher reads a pack of `git pack-objects` with offset deltas and reference deltas
- **THEN** each object has the ID and the content that git gives

#### Scenario: A changed object
- **WHEN** one byte of a blob in the pack is changed and the pack trailer is computed again
- **THEN** the checkout fails, because the commit names a blob that the pack does not hold

#### Scenario: A delta that reads outside its base
- **WHEN** a delta copies bytes after the end of its base
- **THEN** the launcher refuses the pack as corrupt

### Requirement: The pack is bounded

The launcher SHALL hold at most two objects of a pack in memory. It SHALL refuse a pack above 2 GiB, a pack whose objects are more than 8 GiB together after decompression, an object above 512 MiB that takes part in a delta, and a checkout above 8 GiB or 500,000 files, links and directories.

#### Scenario: A small pack of a very large object
- **WHEN** the objects of a pack are larger than the limit after decompression
- **THEN** the launcher stops at the limit with the error "the source is too large"

#### Scenario: A tree that repeats itself
- **WHEN** a few trees name each other so that the commit has more than 500,000 entries
- **THEN** the launcher stops at the limit and writes no file

### Requirement: No file is written before every check has passed

The launcher SHALL check the SHA-256 and the size of the pack, the commit, every tree and blob that the commit reaches, every path, every mode, every symbolic link and every limit before it writes the first file.

#### Scenario: A blob is missing
- **WHEN** the pack does not hold a blob of the commit
- **THEN** the checkout fails, the error names the path and the blob, and the directory is empty

#### Scenario: Another pack
- **WHEN** the SHA-256 of the pack is not the SHA-256 of the snapshot
- **THEN** the checkout fails and the directory is empty

### Requirement: No path of a commit leaves the checkout

The launcher SHALL refuse a name that is empty, `.` or `..`, a name with a `/`, a name that a file system can read as `.git`, two entries with one name, and an unknown mode. It SHALL refuse a symbolic link with an absolute target, a target with more leading `..` parts than the depth of the link, and a target with a `..` part after a name. It SHALL write the links after the files, and SHALL never replace a file.

#### Scenario: Links that leave the directory only together
- **WHEN** the link `a/b/up` points to `../..` and the link `out` points to `a/b/up/../x`
- **THEN** the launcher refuses the commit and names the link `out`

#### Scenario: Two names that a file system does not tell apart
- **WHEN** a commit has the files `A` and `a`, and the file system does not tell them apart
- **THEN** the checkout fails and replaces no file

### Requirement: The files of the commit

The launcher SHALL write regular files, executable files and symbolic links with their modes, and an empty directory for a gitlink. It SHALL write no `.git` directory.

#### Scenario: A commit of a real repository
- **WHEN** the launcher writes a commit with nested directories, an executable file, a symbolic link and an empty file
- **THEN** the files, the modes and the links equal those of a git checkout, and no `.git` exists
