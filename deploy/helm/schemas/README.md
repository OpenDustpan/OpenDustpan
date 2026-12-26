# Kubernetes schemas for `make chart-lint`

`make chart-lint` validates the output of the chart with these files, so it needs
no network. They are not part of the chart package.

The files come from
[yannh/kubernetes-json-schema](https://github.com/yannh/kubernetes-json-schema),
under the Apache License 2.0 (`LICENSE`, with the full text in the `LICENSE`
file at the root of this repository). They are changed: the white space
between the JSON tokens is not there. `schemas.json` names the commit, and gives
the SHA-256 of each stored file and of the file that it comes from.

Do not edit a schema by hand. The lint fails if a file does not match
`schemas.json`. Use the script, from the root of the repository:

```sh
python3 -I deploy/helm/schemas/schemas.py add 1.37.0 batch/v1/Job
python3 -I deploy/helm/schemas/schemas.py update <commit>
```

`add` stores the schema of one more kind or version. `update` reads all schemas
again from another commit. For a new Kubernetes version, change the versions in
`scripts/chart-lint.sh` and add each kind that the lint then names.
