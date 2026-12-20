## 1. Failing tests

- [x] 1.1 Add the test of the largest valid request.
- [x] 1.2 Add the test of a body one byte over the limit.
- [x] 1.3 Add the test of a match that is not UTF-8.

## 2. Implementation

- [x] 2.1 Derive the body limit of the redaction route from the limits of the fields.
- [x] 2.2 State the UTF-8 rule of a match in the API description.

## 3. Check

- [x] 3.1 The test of the largest valid request fails with the old limit.
- [x] 3.2 `make test-changed` passes.
