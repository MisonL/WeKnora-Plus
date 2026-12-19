package utils

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strings"
)

// HashRegistrationOTPAddress returns a stable digest used only to look up the
// active challenge for an address. The address itself is never stored there.
func HashRegistrationOTPAddress(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:])
}

// HashRegistrationOTPCode hashes the candidate with the challenge's random
// salt. The output length is fixed so comparisons use the constant-time path
// for both valid and malformed candidate strings.
func HashRegistrationOTPCode(salt, code string) string {
	sum := sha256.Sum256([]byte(salt + code))
	return hex.EncodeToString(sum[:])
}

// CompareRegistrationOTP checks the salted code digest without an
// early-exiting byte comparison.
func CompareRegistrationOTP(salt, candidate, expectedHash string) bool {
	candidateHash := HashRegistrationOTPCode(salt, candidate)
	formatValid := len(candidate) == 6
	for _, char := range candidate {
		if char < '0' || char > '9' {
			formatValid = false
		}
	}
	return subtle.ConstantTimeCompare([]byte(candidateHash), []byte(expectedHash)) == 1 && formatValid
}
