# Handoff notes: sign-in, MFA and break-glass

This branch is not for a merge. It holds the drafts of the pull request texts
and the check scripts of the open sign-in branches. Delete it when the pull
requests are open.

- `pr-bodies/<name>.md` is the text of a pull request. `RESULTS` is a
  placeholder for the output of the checks. The results in the MFA texts are
  from an older head.
- `scripts/gen_pr.py` holds the text of the pull requests of the trusted header
  sign-in and of the e2e matrix.
- `scripts/chk*.sh` and `scripts/lint3a.sh` are the checks that did not run.
  The paths in them are of the machine that made them.
- `scripts/pc-mutants2.py`, `m3h.json` and `m4.json` are lists of mutants.
  `mut.py` and `mut.sh` run them.
