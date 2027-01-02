package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// serveOptions are the flags of serve and serve-root.
type serveOptions struct {
	port, listen               string
	user, password             string
	readerUser, readerPassword string
	writerUser, writerPassword string
	certFile, keyFile          string
	web                        bool
	webPort, webListen         string
	importDirectory            string
	defaultLanguage            string
	configFile                 string
	expandCommands             bool           // that the file has
	settings                   []string       // NAME=VALUE
	reloads                    []func() error // for dbms.security.reloadTLS()
	clusterTLS                 *tls.Config    // for connections with other servers of the cluster
	login                      bool           // is necessary for clients, see decideLogin
}

func parseServeOptions(args []string) (serveOptions, error) {
	options := serveOptions{
		user: os.Getenv("GQL_BOLT_USERNAME"), password: os.Getenv("GQL_BOLT_PASSWORD"),
		webPort: "8080", webListen: "127.0.0.1",
	}
	values := options.flags()
	for i := 0; i < len(args); i++ {
		flag := args[i]
		if flag == "--web" {
			options.web = true
			continue
		}
		if flag == "--expand-commands" {
			options.expandCommands = true
			continue
		}
		value, known := values[flag]
		if !known {
			return serveOptions{}, fmt.Errorf("unknown flag %q", flag)
		}
		if i++; i == len(args) {
			return serveOptions{}, fmt.Errorf("missing value for %s", flag)
		}
		if flag == "--setting" {
			options.settings = append(options.settings, args[i])
			continue
		}
		*value = args[i]
		if flag == "--web-port" || flag == "--web-listen" {
			options.web = true
		}
	}
	return options, options.check()
}

// flags returns the flags with a value. docs/cli.md describes them.
func (o *serveOptions) flags() map[string]*string {
	return map[string]*string{
		"--port": &o.port, "-p": &o.port, "--listen": &o.listen,
		"--user": &o.user, "--password": &o.password,
		"--reader-user": &o.readerUser, "--reader-password": &o.readerPassword,
		"--writer-user": &o.writerUser, "--writer-password": &o.writerPassword,
		"--tls-cert": &o.certFile, "--tls-key": &o.keyFile,
		"--web-port": &o.webPort, "--web-listen": &o.webListen,
		"--import-dir": &o.importDirectory, "--default-language": &o.defaultLanguage,
		"--config": &o.configFile, "--setting": nil, // can be repeated
	}
}

func (o serveOptions) check() error {
	for _, pair := range []struct{ first, firstValue, second, secondValue string }{
		{"--user", o.user, "--password", o.password},
		{"--reader-user", o.readerUser, "--reader-password", o.readerPassword},
		{"--writer-user", o.writerUser, "--writer-password", o.writerPassword},
		{"--tls-cert", o.certFile, "--tls-key", o.keyFile},
	} {
		if (pair.firstValue == "") != (pair.secondValue == "") {
			return fmt.Errorf("%s and %s must be supplied together", pair.first, pair.second)
		}
	}
	if o.defaultLanguage != "" && o.defaultLanguage != "5" && o.defaultLanguage != "25" {
		return fmt.Errorf("--default-language must be 5 or 25, got %q", o.defaultLanguage)
	}
	if o.port != "" {
		if err := validatePort("--port", o.port); err != nil {
			return err
		}
	}
	return validatePort("--web-port", o.webPort)
}

func validatePort(flag, value string) error {
	port, err := strconv.Atoi(value)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("%s must be an integer between 0 and 65535, got %q", flag, value)
	}
	return nil
}

// users returns the principals of the options with their roles.
func (o serveOptions) users() map[string]boltserver.User {
	users := make(map[string]boltserver.User)
	addConfiguredUser := func(name, pass, role string) {
		if name == "" {
			return
		}
		current, exists := users[name]
		if !exists {
			current.Password = pass
		}
		// A principal may be configured through more than one role flag. Keep
		// the first password and compose capabilities instead of replacing the
		// previously configured role.
		for _, existingRole := range current.Roles {
			if existingRole == role {
				users[name] = current
				return
			}
		}
		current.Roles = append(current.Roles, role)
		users[name] = current
	}
	addConfiguredUser(o.user, o.password, "admin")
	addConfiguredUser(o.readerUser, o.readerPassword, "reader")
	addConfiguredUser(o.writerUser, o.writerPassword, "writer")
	return users
}

// apply sets what the options say about the whole process.
func (o *serveOptions) apply() error {
	if o.configFile != "" {
		if err := o.readConfigFile(); err != nil {
			return err
		}
	}
	for _, setting := range o.settings {
		if name, _, _ := strings.Cut(setting, "="); cypher.UnusedSetting(strings.TrimSpace(name)) {
			fmt.Fprintf(os.Stderr, "GrafQLite has no use for the setting %s and ignores it.\n", name)
		} else if err := cypher.SetAtStartup(setting); err != nil {
			return fmt.Errorf("--setting: %w", err)
		}
	}
	address, _ := cypher.SettingAtStartup(cypher.BoltListenSetting)
	defaultHost, _ := cypher.SettingAtStartup(cypher.DefaultListenSetting)
	host, port, _ := cypher.SplitAddress(address, defaultHost, "7687")
	o.listen, o.port = cmp.Or(o.listen, host), cmp.Or(o.port, port)
	if o.defaultLanguage != "" {
		if err := cypher.SetDefaultLanguage(o.defaultLanguage); err != nil {
			return err
		}
	}
	if o.importDirectory == "" {
		return nil
	}
	return cypher.SetImportDirectory(o.importDirectory)
}

// readConfigFile uses the settings of a file such as neo4j.conf.
func (o *serveOptions) readConfigFile() error {
	problems, err := useConfiguration(o.configFile, o.expandCommands)
	if err == nil && problems != nil {
		err = problems[0]
	}
	return err
}

// useConfiguration uses the settings of a file, and returns what is wrong with
// them. It is an error if nobody can read the file.
func useConfiguration(path string, commands bool) (problems []error, err error) {
	assignments, err := readConfiguration(path, commands)
	if err != nil {
		return nil, err
	}
	strict := !slices.ContainsFunc(assignments, func(setting string) bool {
		return strings.EqualFold(setting, strictValidation+"=false")
	})
	var ignored []string
	for _, setting := range assignments {
		name, _, _ := strings.Cut(setting, "=")
		switch {
		case strings.EqualFold(name, strictValidation):
		case cypher.UnusedSetting(name) || !strict && !cypher.KnownSetting(name):
			if !slices.Contains(ignored, name) {
				ignored = append(ignored, name)
			}
		default:
			if err := cypher.SetAtStartup(setting); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", path, err))
			}
		}
	}
	if ignored != nil && problems == nil {
		fmt.Fprintf(os.Stderr, "GrafQLite has no use for these settings and ignores them: %s\n", strings.Join(ignored, ", "))
	}
	return problems, nil
}

// strictValidation is the setting that refuses names that nobody knows.
const strictValidation = "server.config.strict_validation.enabled"

// reload reads the files with certificates again.
func (o *serveOptions) reload() error {
	var errs []error
	for _, reload := range o.reloads {
		errs = append(errs, reload())
	}
	return errors.Join(errs...)
}

// addresses returns where the server waits for clients.
func (o *serveOptions) addresses() []string {
	addresses := []string{net.JoinHostPort(o.listen, o.port)}
	defaultHost, _ := cypher.SettingAtStartup(cypher.DefaultListenSetting)
	for _, more := range cypher.SettingList(cypher.MoreBoltAddressesSetting) {
		host, port, _ := cypher.SplitAddress(more, defaultHost, "7687")
		addresses = append(addresses, net.JoinHostPort(host, port))
	}
	return addresses
}

// openListeners opens the Bolt listeners, with TLS if the options have a
// certificate, and the query log.
func (o *serveOptions) openListeners(srv *boltserver.Server) ([]net.Listener, error) {
	if directory := cypher.LogDirectory(); directory != "" {
		if err := srv.OpenLogs(directory); err != nil {
			return nil, err
		}
	}
	if err := serveMetrics(srv); err != nil {
		return nil, err
	}
	encrypt, err := o.encryption(srv)
	if err != nil {
		return nil, err
	}
	var listeners []net.Listener
	for _, address := range o.addresses() {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, encrypt(listener))
	}
	local, err := listenOnUnixSocket()
	if err != nil {
		return nil, err
	}
	if local != nil {
		listeners = append(listeners, local)
	}
	return listeners, nil
}

// serveBolt waits for clients until one of the listeners fails, or somebody
// stops the server with SIGTERM or SIGINT. Then it ends the connections, and the
// HTTP servers. A second signal ends the server at once.
func serveBolt(srv *boltserver.Server, listeners []net.Listener, web []*http.Server, database string) error {
	stop, forget := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer forget()
	failed := make(chan error, len(listeners))
	for _, listener := range listeners {
		fmt.Printf("Bolt server listening on %s (%s)\n", listener.Addr(), database)
		serve := srv.Serve
		if listener.Addr().Network() == "unix" && !isTrue(cypher.UnixSocketLoginSetting) {
			serve = srv.ServeWithoutLogin
		}
		go func() { failed <- serve(listener) }()
	}
	select {
	case err := <-failed:
		return err
	case <-stop.Done():
	}
	forget()
	fmt.Println("gql: stopping")
	for _, listener := range listeners {
		_ = listener.Close()
	}
	answered := stopHTTP(web)
	srv.Shutdown(cypher.ShutdownTimeout())
	answered()
	return nil
}

// encryption returns what adds the encryption of the options to a listener.
func (o *serveOptions) encryption(srv *boltserver.Server) (func(net.Listener) net.Listener, error) {
	if level, _ := cypher.SettingAtStartup(cypher.BoltTLSSetting); !strings.EqualFold(level, "DISABLED") {
		return o.encryptionOfPolicy(srv, strings.EqualFold(level, "OPTIONAL"))
	}
	if o.certFile == "" {
		if len(o.reloads) != 0 {
			srv.SetTLSReloader(o.reload)
		}
		return func(plain net.Listener) net.Listener { return plain }, nil
	}
	config, reload, err := newReloadableTLSConfig(o.certFile, o.keyFile)
	if err != nil {
		return nil, err
	}
	o.reloads = append(o.reloads, reload)
	srv.SetTLSReloader(o.reload)
	return func(plain net.Listener) net.Listener { return tls.NewListener(plain, config) }, nil
}

// encryptionOfPolicy is encryption for the settings about it.
func (o *serveOptions) encryptionOfPolicy(srv *boltserver.Server, optional bool) (func(net.Listener) net.Listener, error) {
	policy := clusterPolicyOfSettings("bolt")
	switch {
	case o.certFile != "":
		return nil, fmt.Errorf("--tls-cert and the setting %s exclude each other", cypher.BoltTLSSetting)
	case policy == nil:
		return nil, fmt.Errorf("%s needs %senabled=true", cypher.BoltTLSSetting, cypher.PolicySettings("bolt"))
	}
	encryption, reload, err := policy.open()
	if err != nil {
		return nil, fmt.Errorf("the policy for the encryption of clients: %w", err)
	}
	o.reloads = append(o.reloads, reload)
	srv.SetTLSReloader(o.reload)
	return func(plain net.Listener) net.Listener {
		if optional {
			return optionalTLS{plain, encryption}
		}
		return tls.NewListener(plain, encryption)
	}, nil
}

// optionalTLS is a listener for clients with and without encryption.
type optionalTLS struct {
	net.Listener
	encryption *tls.Config
}

func (l optionalTLS) Accept() (net.Conn, error) {
	connection, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &undecided{Conn: connection, encryption: l.encryption}, nil
}

// undecided is a connection that is encrypted if the first byte of the client
// begins a handshake of TLS.
type undecided struct {
	net.Conn
	encryption *tls.Config
	decide     sync.Once
	chosen     net.Conn
	failure    error
}

func (c *undecided) choose() (net.Conn, error) {
	c.decide.Do(func() {
		first := make([]byte, 1)
		if _, c.failure = io.ReadFull(c.Conn, first); c.failure != nil {
			return
		}
		c.chosen = &begun{c.Conn, first}
		const handshake = 22
		if first[0] == handshake {
			c.chosen = tls.Server(c.chosen, c.encryption)
		}
	})
	return c.chosen, c.failure
}

func (c *undecided) Read(data []byte) (int, error) {
	chosen, err := c.choose()
	if err != nil {
		return 0, err
	}
	return chosen.Read(data)
}

// Write is for a server that has read what the client wants.
func (c *undecided) Write(data []byte) (int, error) {
	chosen, err := c.choose()
	if err != nil {
		return 0, err
	}
	return chosen.Write(data)
}

// begun is a connection whose first byte has been read.
type begun struct {
	net.Conn
	first []byte
}

func (c *begun) Read(data []byte) (int, error) {
	if len(c.first) != 0 && len(data) != 0 {
		count := copy(data, c.first)
		c.first = c.first[count:]
		return count, nil
	}
	return c.Conn.Read(data)
}
