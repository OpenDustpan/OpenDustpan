package accesstoken

import (
	"context"
	"time"
)

// IssueTokenForTest calls the private record constructor of the service with a
// kind of the caller's choice, so that a test can send a hostile kind to this
// layer when every other layer fails.
func IssueTokenForTest(s *Service, k Kind) (Token, error) {
	n, err := s.newToken(context.Background(), tokenSpec{
		at: time.Unix(0, 0), expiresAt: time.Unix(3600, 0),
		principalID: "prn-1", name: "n", kind: k, createdBy: "admin",
	})

	return n.token, err
}

// DecodeCursorForTest calls the private cursor decoder, so that a test can send
// a hostile cursor to this layer, and returns the ID of the cursor.
func DecodeCursorForTest(cursor string) (string, error) {
	_, id, err := decodeCursor(cursor)

	return id, err
}
