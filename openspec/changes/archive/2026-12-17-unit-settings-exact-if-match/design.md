# Match the version returned by the reader

Read all If-Match values from the API header helper. Reject multiple values and parse a single quoted nonnegative integer. Format it with the same function that writes the response ETag and compare the entire string. This also rejects signs and leading zeros. Keep the comparison against the stored version in the existing write transaction.

## ADR check

ADR 270 decision 8 requires the caller to send If-Match. “A conflict changes nothing.” The regression checks the write count before and after each refusal.
