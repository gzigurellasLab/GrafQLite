package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des" //nolint:gosec // for keys that somebody encrypted like this
	"crypto/pbkdf2"
	"crypto/sha1" //nolint:gosec // the default of PKCS #5 for deriving keys
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"os"
)

const encryptedKey = "ENCRYPTED PRIVATE KEY"

var (
	errNoKeyPassword    = errors.New("the private key is encrypted and needs its password")
	errWrongKeyPassword = errors.New("the password of the private key is wrong")
)

// readPrivateKey reads a file in the format PEM. If the key is encrypted, as in
// PKCS #8, the result is not.
func readPrivateKey(path, password string) ([]byte, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(text)
	if block == nil || block.Type != encryptedKey {
		return text, nil
	}
	if password == "" {
		return nil, fmt.Errorf("%s: %w", path, errNoKeyPassword)
	}
	key, err := decryptKey(block.Bytes, password)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), nil
}

// The identifiers of the second encryption scheme in PKCS #5 (RFC 8018).
const (
	schemePBES2 = "1.2.840.113549.1.5.13"
	derivePBDF2 = "1.2.840.113549.1.5.12"
)

var keyHashes = map[string]func() hash.Hash{
	"1.2.840.113549.2.7":  sha1.New,
	"1.2.840.113549.2.8":  sha256.New224,
	"1.2.840.113549.2.9":  sha256.New,
	"1.2.840.113549.2.10": sha512.New384,
	"1.2.840.113549.2.11": sha512.New,
	"1.2.840.113549.2.12": sha512.New512_224,
	"1.2.840.113549.2.13": sha512.New512_256,
}

var keyCiphers = map[string]struct {
	keyLength int
	open      func([]byte) (cipher.Block, error)
}{
	"2.16.840.1.101.3.4.1.2":  {16, aes.NewCipher},
	"2.16.840.1.101.3.4.1.22": {24, aes.NewCipher},
	"2.16.840.1.101.3.4.1.42": {32, aes.NewCipher},
	"1.2.840.113549.3.7":      {24, des.NewTripleDESCipher},
}

func decryptKey(der []byte, password string) ([]byte, error) {
	var file struct {
		Scheme pkix.AlgorithmIdentifier
		Data   []byte
	}
	if _, err := asn1.Unmarshal(der, &file); err != nil {
		return nil, fmt.Errorf("encrypted private key: %w", err)
	}
	if name := file.Scheme.Algorithm.String(); name != schemePBES2 {
		return nil, unknownEncryption(name)
	}
	var scheme struct{ Derivation, Cipher pkix.AlgorithmIdentifier }
	if _, err := asn1.Unmarshal(file.Scheme.Parameters.FullBytes, &scheme); err != nil {
		return nil, fmt.Errorf("encrypted private key: %w", err)
	}
	if name := scheme.Derivation.Algorithm.String(); name != derivePBDF2 {
		return nil, unknownEncryption(name)
	}
	var derivation struct {
		Salt       []byte
		Iterations int
		KeyLength  int                      `asn1:"optional"`
		Hash       pkix.AlgorithmIdentifier `asn1:"optional"`
	}
	if _, err := asn1.Unmarshal(scheme.Derivation.Parameters.FullBytes, &derivation); err != nil {
		return nil, fmt.Errorf("encrypted private key: %w", err)
	}
	newHash := sha1.New
	if name := derivation.Hash.Algorithm.String(); name != "" {
		if newHash = keyHashes[name]; newHash == nil {
			return nil, unknownEncryption(name)
		}
	}
	name := scheme.Cipher.Algorithm.String()
	known, ok := keyCiphers[name]
	if !ok {
		return nil, unknownEncryption(name)
	}
	var start []byte
	if _, err := asn1.Unmarshal(scheme.Cipher.Parameters.FullBytes, &start); err != nil {
		return nil, fmt.Errorf("encrypted private key: %w", err)
	}
	key, err := pbkdf2.Key(newHash, password, derivation.Salt, derivation.Iterations, known.keyLength)
	if err != nil {
		return nil, fmt.Errorf("encrypted private key: %w", err)
	}
	block, err := known.open(key)
	if err != nil {
		return nil, err
	}
	size := block.BlockSize()
	if len(start) != size || len(file.Data) == 0 || len(file.Data)%size != 0 {
		return nil, errors.New("encrypted private key: wrong length")
	}
	plain := make([]byte, len(file.Data))
	cipher.NewCBCDecrypter(block, start).CryptBlocks(plain, file.Data)
	fill := int(plain[len(plain)-1])
	if fill == 0 || fill > size || !bytes.HasSuffix(plain, bytes.Repeat([]byte{byte(fill)}, fill)) {
		return nil, errWrongKeyPassword
	}
	plain = plain[:len(plain)-fill]
	if _, err := x509.ParsePKCS8PrivateKey(plain); err != nil {
		return nil, errWrongKeyPassword // wrong ones can look right at the end
	}
	return plain, nil
}

func unknownEncryption(name string) error {
	return fmt.Errorf("gql cannot read a private key with the encryption %s; encrypt it with openssl pkcs8 -topk8 -v2 aes-256-cbc", name)
}
