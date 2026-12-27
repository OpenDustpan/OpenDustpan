### A backup after the redaction of a job log

- Earlier builds recorded a wrong size and MD5 for the log version that a
  redaction makes. Each later backup ends `failed`, and no restore can run.
  The error names the blob of the log and ends with "the SQL data names" and
  a number of bytes. The log itself is not damaged.
- This build records the right values for a new redaction. It does not change
  the records of an earlier build.
- What to do: redact the current version of each such log one more time, as
  the jobs guide shows. Send `[redacted]` as the match. The text of the log
  does not change. The new version has a right record, and the next backup
  succeeds. For a dev data directory you can run
  `opendustpan dev reset` instead, which starts with an empty database.
