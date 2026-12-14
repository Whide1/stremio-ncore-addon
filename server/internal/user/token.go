package user

import (
	"crypto/rand"
	"encoding/base32"
	"strings"
)

var tokenEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewToken returns 20 random bytes as lowercase unpadded base32 (32 chars).
func NewToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return strings.ToLower(tokenEncoding.EncodeToString(b))
}
