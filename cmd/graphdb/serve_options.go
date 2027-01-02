package main

import (
	"cmp"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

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
	settings                   []string       // NAME=VALUE
	reloads                    []func() error // for dbms.security.reloadTLS()
	clusterTLS                 *tls.Config    // for connections with other servers of the cluster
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
		"--setting": nil, // can be repeated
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
	cypher.SetAuthEnabled(len(o.users()) != 0)
	for _, setting := range o.settings {
		if err := cypher.SetAtStartup(setting); err != nil {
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

// reload reads the files with certificates again.
func (o *serveOptions) reload() error {
	var errs []error
	for _, reload := range o.reloads {
		errs = append(errs, reload())
	}
	return errors.Join(errs...)
}

// openListener opens the Bolt listener, with TLS if the options have a
// certificate, and the query log.
func (o *serveOptions) openListener(srv *boltserver.Server) (net.Listener, error) {
	if directory := cypher.LogDirectory(); directory != "" {
		if err := srv.OpenLogs(directory); err != nil {
			return nil, err
		}
	}
	address := net.JoinHostPort(o.listen, o.port)
	if o.certFile == "" {
		if len(o.reloads) != 0 {
			srv.SetTLSReloader(o.reload)
		}
		return net.Listen("tcp", address)
	}
	config, reload, err := newReloadableTLSConfig(o.certFile, o.keyFile)
	if err != nil {
		return nil, err
	}
	o.reloads = append(o.reloads, reload)
	srv.SetTLSReloader(o.reload)
	return tls.Listen("tcp", address, config)
}
