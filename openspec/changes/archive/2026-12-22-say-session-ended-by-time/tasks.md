## 1. Tests first

- [x] 1.1 SECURITY. Add the hostile tables of the service, the cookie check and the HTTP answer (design, "Layers"). Check: `go test ./pkg/session ./internal/sessionauth ./internal/api/server -run 'EndedByTime|PlainRefusal'`

## 2. Implementation

- [x] 2.1 Return the error of time from pkg/session/service.go and internal/sessionauth/sessionauth.go.
- [x] 2.2 Add the code to internal/errcode and to each answer of a 401 for a session. Check: `go test ./internal/errcode/...`

## 3. Definition of done

- [x] 3.1 Update docs/guides/console-sign-in.md, docs/reference/tool-neutral-error-codes.md and the API description.
- [ ] 3.2 Run the full check. Check: `make check` with zero findings. Confirmed by: CI
