## 1. Enforce the documented write precondition

- [x] 1.1 Exercise invalid versions, empty fields and repeated If-Match values through the handler. Check the response and verify the store received no write.
- [x] 1.2 Use the ETag formatter to enforce one exact quoted version on the three write routes. Run the settings package under the race detector.
