package auth

import (
	"errors"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// VerifyPassword checks a plaintext password against a stored bcrypt
// hash. Returns nil on success, errInvalidCredentials otherwise.
func VerifyPassword(stored, plaintext string) error {
	if stored == "" {
		return errors.New("auth: stored password empty")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(stored), []byte(plaintext)); err != nil {
		return errInvalidCredentials
	}
	return nil
}

// errInvalidCredentials is the single sentinel both paths return so a
// caller can't distinguish bcrypt-fail from legacy-fail.
var errInvalidCredentials = errors.New("auth: invalid credentials")

// HashPassword produces a bcrypt hash suitable for storing in User.password.
// Callers use this for password change + new-user flows. cost defaults to
// bcrypt.DefaultCost (10) when 0 is passed.
func HashPassword(plaintext string, cost int) (string, error) {
	if cost == 0 {
		cost = bcrypt.DefaultCost
	}
	h, err := bcrypt.GenerateFromPassword([]byte(plaintext), cost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

const (
	minPasswordChars = 8
	// maxPasswordBytes is bcrypt's limit; it refuses anything longer.
	maxPasswordBytes = 72
)

// ErrPasswordLength is a new password bcrypt can't take or that is too short.
var ErrPasswordLength = errors.New("password must be at least 8 characters and at most 72 bytes")

// CheckNewPassword is the rule for every password a person sets. Existing
// ones are never checked against it.
func CheckNewPassword(plaintext string) error {
	if utf8.RuneCountInString(plaintext) < minPasswordChars || len(plaintext) > maxPasswordBytes {
		return ErrPasswordLength
	}
	return nil
}

// StubPasswordCost is the bcrypt cost the OAuth signup path uses when
// minting the throwaway password hash for an OAuth-only account (a
// bcrypt of a random secret, so password login is impossible). Every
// human-set password in kuso is hashed at bcrypt.DefaultCost (10), so
// the cost doubles as a durable marker: cost==StubPasswordCost means
// "this account has never had a user-chosen password".
const StubPasswordCost = bcrypt.MinCost // 4

// IsStubPasswordHash reports whether stored is an OAuth-signup stub
// hash (see StubPasswordCost). Used by the OAuth account-linking flow
// to tell "OAuth-only account from before provider IDs were recorded"
// apart from "local account with a real password" — only the former is
// safe to auto-link to an OAuth identity by username.
func IsStubPasswordHash(stored string) bool {
	c, err := bcrypt.Cost([]byte(stored))
	return err == nil && c == StubPasswordCost
}
