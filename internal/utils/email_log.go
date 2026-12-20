package utils

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// RedactEmail identifies a mailbox in a log line without writing the address
// down. It returns the first 8 hex characters of the SHA-256 of the
// normalized (trimmed, lower-cased) address: two lines about the same account
// carry the same reference. The value is a short fingerprint, not
// anonymization — an unsalted hash of an enumerable address (a known company
// domain plus common names) can be matched offline — so do not treat it as an
// anonymous identifier to share outside the log.
//
// Addresses are personal data, and the credential-recovery flows already log
// this reference form, so anything that needs to tie a handler line to a mail
// delivery line can compare the values directly. An empty address yields an
// empty reference so the caller's log line stays readable.
func RedactEmail(email string) string {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])[:8]
}
