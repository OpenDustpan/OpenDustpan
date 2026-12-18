// Package modeladapter holds what the adapters of the model port share: the
// HTTP client with its dial guard, the call of one endpoint, the error
// mapping, the wait of a rate limit and the conversation key. The adapter of
// each format is in its own package below this one. No code here names a
// provider or a host: a difference between servers is a field of the
// connection document.
package modeladapter

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

// Limits of a call.
const (
	// CallTimeout is the longest time of one call.
	CallTimeout = 10 * time.Minute
	// IdleTimeout is the longest time without a byte of a stream.
	IdleTimeout = 2 * time.Minute
	// MaxBodyBytes is the largest body of an answer.
	MaxBodyBytes = 4 << 20
	// MaxWait is the longest wait that the adapter reports as a retry wait.
	// The loop stops a run for a longer wait.
	MaxWait = 5 * time.Minute

	// conversationKeyChars is the length of the conversation key.
	conversationKeyChars = 26
)

// DefaultUserAgent is the User-Agent of a call when the document sets none.
const DefaultUserAgent = "opendustpan-agent/1"

// ConversationKey returns the conversation key for the ID of the first run
// of a conversation: the first 26 characters of the lower-case base32 of
// HMAC-SHA256 over the ID, with the HMAC key of the installation. The key
// holds no run ID, subject, namespace or name.
func ConversationKey(hmacKey []byte, conversation agent.RunID) string {
	mac := hmac.New(sha256.New, hmacKey)
	mac.Write([]byte(conversation))

	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(mac.Sum(nil))

	return strings.ToLower(enc)[:conversationKeyChars]
}
