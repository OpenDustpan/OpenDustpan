# source-checkout Specification

## Purpose
The launcher checks the contents of the Git pack and prepares the working directory for the exact commit of the job before the first step runs.

## Requirements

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

The launcher SHALL hold at most one object of a pack in memory. It SHALL refuse a pack above 2 GiB, a pack whose objects are more than 8 GiB together after decompression, an object above 512 MiB that takes part in a delta, and a checkout above 8 GiB or 500,000 files, links and directories.

#### Scenario: A small pack of a very large object
- **WHEN** the objects of a pack are larger than the limit after decompression
- **THEN** the launcher stops at the limit with the error "the source is too large"

#### Scenario: A tree that repeats itself
- **WHEN** a few trees name each other so that the commit has more than 500,000 entries
- **THEN** the launcher stops at the limit and writes no file

### Requirement: The parts of a commit are bounded

The launcher SHALL refuse a pack above 1,000,000 objects, a tree above 64 MiB, a path above 4,096 bytes, a path with more than 128 directories above its last part, a name above 255 bytes and a link target above 4,095 bytes. It SHALL stop the work after 10 minutes. Each error SHALL name the limit and its value.

#### Scenario: A path that is too long
- **WHEN** a commit has a file whose path has 4,097 bytes
- **THEN** the launcher writes no file, and the error names the limit of 4,096 bytes

### Requirement: No file is written before every check of the content has passed

The launcher SHALL check the SHA-256 and the size of the pack, the commit, every tree and blob that the commit reaches, every path, every mode, every symbolic link and every limit before it writes the first file. An error of the file system during the write, for example a full disk or two names that it does not tell apart, SHALL fail the phase, and no step SHALL start.

#### Scenario: A blob is missing
- **WHEN** the pack does not hold a blob of the commit
- **THEN** the checkout fails, the error names the path and the blob, and the directory is empty

#### Scenario: Another pack
- **WHEN** the SHA-256 of the pack is not the SHA-256 of the snapshot
- **THEN** the checkout fails and the directory is empty

### Requirement: No path of a commit leaves the checkout

The launcher SHALL refuse a name that is empty, `.` or `..`, a name with a `/`, a name that a file system can read as `.git`, two entries with one name, and an unknown mode. It SHALL refuse a symbolic link with an absolute target, a target with more leading `..` parts than the link has parent directories below the checkout, and a target with a `..` part after a name. It SHALL write the links after the files, and SHALL never replace a file or use a directory that exists.

#### Scenario: Links that leave the directory only together
- **WHEN** the link `a/b/up` points to `../..` and the link `out` points to `a/b/up/../x`
- **THEN** the launcher refuses the commit and names the link `out`

#### Scenario: Two names that a file system does not tell apart
- **WHEN** a commit has the files `A` and `a`, and the file system does not tell them apart
- **THEN** the checkout fails and replaces no file

### Requirement: The files of the commit

The launcher SHALL write regular files, executable files and symbolic links with their modes, whatever the umask is, and an empty directory for a gitlink. It SHALL write no `.git` directory.

#### Scenario: A commit of a real repository
- **WHEN** the launcher writes a commit with nested directories, an executable file, a symbolic link and an empty file
- **THEN** the files, the modes and the links equal those of a git checkout, and no `.git` exists

### Requirement: The commit does not choose the plan of a phase

In a plan phase, the launcher SHALL refuse a commit that has an entry at the path of an output that a step declares, or a file or a symbolic link at a directory above that path and below the directory of the code location. The reason SHALL name the entry and say how to correct it.

#### Scenario: An old plan file in the repository

- **WHEN** a commit has the file `tfplan`, and a step of the plan phase declares the output `tfplan`
- **THEN** the phase ends as failed with exit code 68, no step starts, and the server stores no plan

#### Scenario: A link that leads to nothing yet

- **WHEN** a commit has a link at the path of an output, and the target of the link does not exist
- **THEN** the phase ends as failed with exit code 68, and no step starts

### Requirement: The checkout ends with its claim

The launcher SHALL renew its claim during the download and the checkout. It SHALL stop both when the claim is lost or the job is canceled.

#### Scenario: A cancel during the checkout
- **WHEN** a person cancels the job while the launcher writes the files
- **THEN** the launcher stops the checkout, and no step starts
