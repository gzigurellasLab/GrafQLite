package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// clusterPolicy says how the servers of a cluster encrypt their connections,
// and whom they trust. Its files are in a directory, if their paths are not
// absolute.
type clusterPolicy struct {
	directory, privateKey, certificate string
	password                           string // of the private key
	trusted, revoked                   string // directories
	clientAuth                         string // REQUIRE, OPTIONAL, or NONE
	verifyHost, trustAll               bool
	versions, ciphers                  []string
	forClients                         bool // no server uses it to connect to another one
}

// clusterPolicyOfSettings returns the policy for a kind of connections, such as
// cluster, or nil if they are not encrypted.
func clusterPolicyOfSettings(kind string) *clusterPolicy {
	prefix := cypher.PolicySettings(kind)
	text := func(name string) string {
		value, _ := cypher.SettingAtStartup(prefix + name)
		return value
	}
	isTrue := func(name string) bool { return strings.EqualFold(text(name), "true") }
	if !isTrue("enabled") {
		return nil
	}
	return &clusterPolicy{
		forClients: kind != "cluster",
		directory:  text("base_directory"), privateKey: text("private_key"), certificate: text("public_certificate"),
		password: text("private_key_password"),
		trusted:  text("trusted_dir"), revoked: text("revoked_dir"), clientAuth: strings.ToUpper(text("client_auth")),
		verifyHost: isTrue("verify_hostname"), trustAll: isTrue("trust_all"),
		versions: cypher.SettingList(prefix + "tls_versions"),
		ciphers:  cypher.SettingList(prefix + "ciphers"),
	}
}

// open reads the files. The configuration is for both sides of a connection.
// The function reads the certificate and the revoked ones again.
func (p clusterPolicy) open() (*tls.Config, func() error, error) {
	certificate := &reloadableTLSCertificate{certificateFile: p.path(p.certificate), privateKeyFile: p.path(p.privateKey), password: p.password}
	var revoked atomic.Pointer[[]*x509.RevocationList]
	reload := func() error {
		lists, err := readRevocations(p.path(p.revoked))
		if err != nil {
			return err
		}
		if err := certificate.reload(); err != nil {
			return err
		}
		revoked.Store(&lists)
		return nil
	}
	if err := reload(); err != nil {
		return nil, nil, err
	}
	config := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: certificate.getCertificate,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return certificate.getCertificate(nil)
		},
	}
	if err := p.setVersions(config); err != nil {
		return nil, nil, err
	}
	if p.trustAll {
		config.InsecureSkipVerify = true //nolint:gosec // the setting is for tests, and off by default
		if p.clientAuth == "REQUIRE" {
			config.ClientAuth = tls.RequireAnyClientCert
		}
		return config, reload, nil
	}
	if _, err := os.Stat(p.path(p.trusted)); p.forClients && p.clientAuth != "REQUIRE" && errors.Is(err, os.ErrNotExist) {
		return config, reload, nil
	}
	roots, err := readTrusted(p.path(p.trusted))
	if err != nil {
		return nil, nil, err
	}
	config.RootCAs, config.ClientCAs = roots, roots
	switch p.clientAuth {
	case "REQUIRE":
		config.ClientAuth = tls.RequireAndVerifyClientCert
	case "OPTIONAL":
		config.ClientAuth = tls.VerifyClientCertIfGiven
	}
	config.InsecureSkipVerify = !p.verifyHost //nolint:gosec // VerifyConnection checks all but the name
	config.VerifyConnection = func(state tls.ConnectionState) error {
		chains := state.VerifiedChains
		if len(chains) == 0 && len(state.PeerCertificates) != 0 {
			others := x509.NewCertPool()
			for _, one := range state.PeerCertificates[1:] {
				others.AddCert(one)
			}
			var err error
			chains, err = state.PeerCertificates[0].Verify(x509.VerifyOptions{
				Roots: roots, Intermediates: others, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
			})
			if err != nil {
				return err
			}
		}
		return checkRevocations(chains, *revoked.Load())
	}
	return config, reload, nil
}

func (p clusterPolicy) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(p.directory, name)
}

func (p clusterPolicy) setVersions(config *tls.Config) error {
	var versions []uint16
	for _, name := range p.versions {
		switch strings.ToUpper(name) {
		case "TLSV1.2":
			versions = append(versions, tls.VersionTLS12)
		case "TLSV1.3":
			versions = append(versions, tls.VersionTLS13)
		default:
			return fmt.Errorf("the TLS version %q is not supported, only TLSv1.2 and TLSv1.3 are", name)
		}
	}
	if len(versions) != 0 {
		config.MinVersion, config.MaxVersion = slices.Min(versions), slices.Max(versions)
	}
	for _, name := range p.ciphers {
		at := slices.IndexFunc(tls.CipherSuites(), func(suite *tls.CipherSuite) bool { return suite.Name == name })
		if at < 0 {
			return fmt.Errorf("the cipher suite %q is not supported", name)
		}
		config.CipherSuites = append(config.CipherSuites, tls.CipherSuites()[at].ID)
	}
	return nil
}

// eachBlock calls a function with every PEM block of a kind in the files of a
// directory.
func eachBlock(directory, kind string, do func(der []byte) error) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		if info, err := os.Stat(path); err != nil {
			return err
		} else if info.IsDir() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found := false
		for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
			if block.Type != kind {
				continue
			}
			found = true
			if err := do(block.Bytes); err != nil {
				return fmt.Errorf("read %s: %w", path, err)
			}
		}
		if !found {
			return fmt.Errorf("read %s: it has no %s", path, kind)
		}
	}
	return nil
}

func readTrusted(directory string) (*x509.CertPool, error) {
	pool, count := x509.NewCertPool(), 0
	err := eachBlock(directory, "CERTIFICATE", func(der []byte) error {
		certificate, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		pool.AddCert(certificate)
		count++
		return nil
	})
	if err == nil && count == 0 {
		err = fmt.Errorf("the directory %s has no trusted certificate", directory)
	}
	return pool, err
}

func readRevocations(directory string) ([]*x509.RevocationList, error) {
	var lists []*x509.RevocationList
	err := eachBlock(directory, "X509 CRL", func(der []byte) error {
		list, err := x509.ParseRevocationList(der)
		lists = append(lists, list)
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return lists, err
}

// checkRevocations fails unless a chain has no revoked certificate.
func checkRevocations(chains [][]*x509.Certificate, lists []*x509.RevocationList) error {
	var problem error
	for _, chain := range chains {
		if problem = checkChain(chain, lists); problem == nil {
			return nil
		}
	}
	return problem
}

func checkChain(chain []*x509.Certificate, lists []*x509.RevocationList) error {
	for i, certificate := range chain[:len(chain)-1] {
		for _, list := range lists {
			if !bytes.Equal(list.RawIssuer, certificate.RawIssuer) || list.CheckSignatureFrom(chain[i+1]) != nil {
				continue
			}
			for _, entry := range list.RevokedCertificateEntries {
				if entry.SerialNumber.Cmp(certificate.SerialNumber) == 0 {
					return fmt.Errorf("the certificate with the serial number %v is revoked", entry.SerialNumber)
				}
			}
		}
	}
	return nil
}
