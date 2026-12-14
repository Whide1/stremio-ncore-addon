package user

import "golang.org/x/crypto/bcrypt"

const passwordCost = 10

func HashPassword(pw string) (string, error) {
	// bcryptjs silently truncates to 72 bytes; bcrypt here would error.
	b := []byte(pw)
	if len(b) > 72 {
		b = b[:72]
	}
	h, err := bcrypt.GenerateFromPassword(b, passwordCost)
	return string(h), err
}

func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}
