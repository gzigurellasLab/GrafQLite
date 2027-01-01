package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// encryptKey replaces the key in a file as the manual of Neo4j shows.
func encryptKey(t *testing.T, path, password string, options ...string) {
	t.Helper()
	arguments := append([]string{"pkcs8", "-topk8", "-in", path, "-out", path + ".new", "-passout", "pass:" + password}, options...)
	if output, err := exec.Command("openssl", arguments...).CombinedOutput(); err != nil {
		t.Fatalf("openssl: %v, %s", err, output)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptedPrivateKeys(t *testing.T) {
	authority := newTestAuthority(t)
	for _, test := range []struct{ options, password, problem string }{
		{"", "päss word", ""}, // what this version of openssl prefers
		{"-v2 aes-256-cbc -v2prf hmacWithSHA512", "päss word", ""},
		{"-v2 aes-192-cbc -v2prf hmacWithSHA384", "päss word", ""},
		{"-v2 aes-128-cbc -v2prf hmacWithSHA1", "päss word", ""},
		{"-v2 des3 -v2prf hmacWithSHA224 -iter 5", "päss word", ""},
		{"", "other", "the password of the private key is wrong"},
		{"", "", "needs its password"},
		{"-v2 camellia-256-cbc", "päss word", "the encryption 1.2.392.200011.61.1.1.1.4"},
		{"-scrypt", "päss word", "1.3.6.1.4.1.11591.4.11"},
	} {
		directory := authority.directory(2, "localhost")
		encryptKey(t, filepath.Join(directory, "private.key"), "päss word", strings.Fields(test.options)...)
		policy := clusterPolicy{directory: directory, privateKey: "private.key", password: test.password, certificate: "public.crt", trusted: "trusted", revoked: "revoked"}
		_, _, err := policy.open()
		switch {
		case test.problem == "" && err != nil:
			t.Errorf("%q: %v", test.options, err)
		case test.problem != "" && (err == nil || !strings.Contains(err.Error(), test.problem)):
			t.Errorf("%q with the password %q: got %v, want %s", test.options, test.password, err, test.problem)
		}
	}
	policy := clusterPolicy{directory: authority.directory(2, "localhost"), privateKey: "private.key", password: "not needed", certificate: "public.crt", trusted: "trusted", revoked: "revoked"}
	if _, _, err := policy.open(); err != nil {
		t.Errorf("a key without encryption: %v", err)
	}
}
