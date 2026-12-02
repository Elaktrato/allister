// Package auth holds the pure building blocks of the optional password lock:
// password hashing, session tokens, login throttling, client addresses and the
// post-login redirect check. It knows nothing about media types.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// MinPasswordLen is the shortest password the app accepts (in characters),
// MaxPasswordLen the longest (in bytes; bounds the hashing work).
const (
	MinPasswordLen = 8
	MaxPasswordLen = maxPwLen
)

// CheckNewPassword returns ErrWeakPassword unless pw has at least
// MinPasswordLen characters and at most MaxPasswordLen bytes.
func CheckNewPassword(pw string) error {
	if len([]rune(pw)) < MinPasswordLen || len(pw) > MaxPasswordLen {
		return ErrWeakPassword
	}
	return nil
}

const (
	algorithm  = "pbkdf2-sha256"
	iterations = 600000
	minIter    = 100000
	maxIter    = 10000000
	saltLen    = 16
	keyLen     = 32
	maxPwLen   = 1024 // bytes; bounds the work an attacker can request
)

// HashPassword returns "pbkdf2-sha256$<iterations>$<salt b64>$<hash b64>"
// with a fresh random salt.
func HashPassword(pw string) (string, error) {
	if len(pw) < MinPasswordLen || len(pw) > maxPwLen {
		return "", fmt.Errorf("auth: password must be %d to %d bytes", MinPasswordLen, maxPwLen)
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, iterations, keyLen)
	if err != nil {
		return "", fmt.Errorf("auth: hash: %w", err)
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", algorithm, iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// CheckPassword reports whether pw matches the encoded hash. Any malformed or
// out-of-range encoding is simply false. The comparison is constant time.
func CheckPassword(encoded, pw string) bool {
	if len(pw) > maxPwLen {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != algorithm {
		return false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < minIter || n > maxIter {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := enc.DecodeString(parts[3])
	if err != nil || len(want) != keyLen {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, n, keyLen)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
