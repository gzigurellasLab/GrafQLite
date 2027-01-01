package boltserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// ownPasswordVersion names the hash of new passwords. Users from Neo4j can
// keep the hashes that they have there, with version 0 or 1.
const ownPasswordVersion = "gql2"

func hashPassword(password string) (encoded, salt string) {
	rawSalt := make([]byte, 16)
	rand.Read(rawSalt) // never fails
	return hex.EncodeToString(passwordDigest("", password, rawSalt)), hex.EncodeToString(rawSalt)
}

func passwordDigest(version, password string, salt []byte) []byte {
	digest, rounds := []byte(password), 100_000
	switch version {
	case "0":
		rounds = 1
	case "1":
		rounds = 1024
	}
	for i := 0; i < rounds; i++ {
		h := sha256.New()
		if i == 0 || version == "" { // Neo4j uses the salt only once
			h.Write(salt)
		}
		h.Write(digest)
		digest = h.Sum(nil)
	}
	return digest
}

var encryptedPasswordRE = regexp.MustCompile(`^(\d|gql2),((?:[0-9A-Fa-f]{2})+),((?:[0-9A-Fa-f]{2})+)$`)

// encryptedPassword reads '<encryption-version>,<hash>,<salt>'.
func encryptedPassword(text string) (*passwordValue, error) {
	parts := encryptedPasswordRE.FindStringSubmatch(text)
	if parts == nil {
		return nil, describedArgumentError(gqlstatus.New("42001").Because("22N04", "*", "password format", "''<encryption-version>,<hash>,<salt>''"),
			"Incorrect format of encrypted password. Correct format is '<encryption-version>,<hash>,<salt>'.")
	}
	password := &passwordValue{version: parts[1], hash: strings.ToLower(parts[2]), salt: strings.ToLower(parts[3])}
	switch password.version {
	case ownPasswordVersion:
		password.version = ""
	case "0", "1":
	default:
		return nil, argumentError("The encryption version specified is not available.")
	}
	return password, nil
}
