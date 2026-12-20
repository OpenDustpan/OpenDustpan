## 1. Failing tests

- [x] 1.1 A test over the command table sets each bool variable of each command to `maybe` and wants `cli.ErrBadBool` with the variable and without the value.
- [x] 1.2 A test for each client command shows that the command sends no request.

## 2. Implementation

- [x] 2.1 `Setting.Bool` returns the error of a bad value; remove `EnvBool`.
- [x] 2.2 Each register function returns the error, and each command stops on it before the parse of its flags.
- [x] 2.3 `Resolve` uses the same parser and error text.
- [x] 2.4 The error of `EnvBoolStrict` does not hold the value.
- [x] 2.5 The configuration reference says that each command refuses a bad value.

## 3. Check

- [x] 3.1 Each guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.
