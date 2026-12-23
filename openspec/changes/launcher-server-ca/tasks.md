## 1. Launcher

- [ ] 1.1 SECURITY. Read and check the file. One hostile test for each row of the table of checks, and a test with the link layout of a ConfigMap mount (`ca.crt -> ..data/ca.crt`, `..data -> ..<time>`). A test with a link to a file in the work directory, and with a `--work-dir` that is a link. A test with a damaged block of a certificate and of a private key before a good CA. A bundle with a comment line for each certificate is accepted, also with CRLF. A block with `#` on each line is refused. A file of the user of the steps on a read-only mount is accepted, and on another mount refused, also for user 0. A refusal at the start reaches no server, so it has no audit entry. For each guard, a test that fails without it.
- [ ] 1.2 SECURITY. The pool of the connection. Tests with a real TLS server: a server of the private CA with and without the flag, a server of another CA, a wrong name, an HTTPS proxy with a certificate of the added CA (refused), a server behind a proxy, and a redirect to another host with a certificate of the added CA (refused). A second dial to another host does not have the added CA. No test turns a check off.
- [ ] 1.3 The flag, the usage text and the exit code 64. The error text of a private key has no byte of the file.
- [ ] 1.4 The log of the launcher names each added CA before the session exchange, and warns when it cannot read the roots of the image.

## 2. Server

- [ ] 2.1 SECURITY. The field of the session exchange, with one hostile test for each limit in the handler, the service and the store, and the denied audit entry in the audit log.
- [ ] 2.2 The store, on both databases, with conformance tests, and the field of the job document. A canceling job and a session of a sweep open their session with a list. The API description and the clients come from a new run of their generators.

## 3. End to end and docs

- [ ] 3.1 An e2e test with the launcher binary and a server of a private CA: a plan phase runs, and the job names the CA.
- [ ] 3.2 `docs/reference/launcher.md`: the flag, the checks and the errors. `docs/guides/runners.md`: a server with a private CA, with the step image, and the command that removes other text from a CA bundle. A test runs the commands.
- [ ] 3.3 Usability check of the path from the first failed job to a job that runs.
