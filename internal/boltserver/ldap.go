package boltserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/go-ldap/ldap/v3"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const ldapProvider = "ldap"

// directory checks the passwords of users in an LDAP directory.
type directory struct{ settings *cypher.Directory }

// check logs in to the directory as the user, and reads the groups.
func (d *directory) check(principal, password string) (*externalLogin, error) {
	if principal == "" || password == "" {
		return nil, errWrongCredentials // many directories accept every user without a password
	}
	name := strings.ReplaceAll(d.settings.UserTemplate, "{0}", escapedIn(d.settings.UserTemplate, principal))
	if d.settings.SearchForUser {
		entry, err := d.withSystemAccount(func(conn *ldap.Conn) (*externalLogin, error) {
			filter := fmt.Sprintf("(%s=%s)", d.settings.UserAttribute, ldap.EscapeFilter(principal))
			found, err := d.search(conn, filter)
			return &externalLogin{id: found.DN}, err
		})
		if err != nil {
			return nil, err
		}
		name = entry.id
	}
	conn, err := d.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close() //nolint:errcheck
	if err := d.bind(conn, name, password); err != nil {
		return nil, err
	}
	login := &externalLogin{id: name}
	switch {
	case !d.settings.NeedsGroups():
		return login, nil
	case d.settings.UseSystemAccount:
		return d.groupsOf(principal)
	}
	return d.readGroups(conn, principal)
}

// groupsOf reads the groups of a user with the system account.
func (d *directory) groupsOf(principal string) (*externalLogin, error) {
	return d.withSystemAccount(func(conn *ldap.Conn) (*externalLogin, error) { return d.readGroups(conn, principal) })
}

func (d *directory) withSystemAccount(do func(*ldap.Conn) (*externalLogin, error)) (*externalLogin, error) {
	conn, err := d.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close() //nolint:errcheck
	if err := d.bind(conn, d.settings.SystemUser, d.settings.SystemPassword); err != nil {
		return nil, fmt.Errorf("%w: the system account: %w", errAuthProviderFailed, err)
	}
	return do(conn)
}

func (d *directory) connect() (*ldap.Conn, error) {
	address := d.settings.Host
	if !strings.Contains(address, "://") {
		address = "ldap://" + address
	}
	host, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAuthProviderFailed, err)
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host.Hostname()}
	conn, err := ldap.DialURL(address, ldap.DialWithTLSDialer(config, &net.Dialer{Timeout: d.settings.ConnectTimeout}))
	if err != nil {
		return nil, failedDirectory(err)
	}
	if d.settings.ReadTimeout > 0 {
		conn.SetTimeout(d.settings.ReadTimeout)
	}
	if d.settings.StartTLS {
		if err := conn.StartTLS(config); err != nil {
			_ = conn.Close()
			return nil, failedDirectory(err)
		}
	}
	return conn, nil
}

func (d *directory) bind(conn *ldap.Conn, name, password string) error {
	var err error
	if strings.EqualFold(d.settings.Mechanism, "DIGEST-MD5") {
		host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(d.settings.Host, "ldaps://"), "ldap://"), ":")
		err = conn.MD5Bind(host, name, password)
	} else {
		err = conn.Bind(name, password)
	}
	switch {
	case err == nil:
		return nil
	case ldap.IsErrorAnyOf(err, ldap.LDAPResultInvalidCredentials, ldap.LDAPResultInvalidDNSyntax, ldap.LDAPResultNoSuchObject,
		ldap.LDAPResultInappropriateAuthentication, ldap.LDAPResultInsufficientAccessRights, ldap.LDAPResultConstraintViolation, ldap.LDAPResultUnwillingToPerform):
		return fmt.Errorf("%w: %w", errWrongCredentials, err)
	}
	return failedDirectory(err)
}

func failedDirectory(err error) error {
	var network net.Error
	if errors.As(err, &network) && network.Timeout() || ldap.IsErrorAnyOf(err, ldap.LDAPResultTimeLimitExceeded) || strings.Contains(err.Error(), "timed out") {
		return fmt.Errorf("%w: %w", errAuthProviderTimeout, err)
	}
	return fmt.Errorf("%w: %w", errAuthProviderFailed, err)
}

// search finds the one entry of a user.
func (d *directory) search(conn *ldap.Conn, filter string) (*ldap.Entry, error) {
	found, err := d.searchAll(conn, filter)
	switch {
	case err != nil:
		return &ldap.Entry{}, err
	case len(found) != 1:
		return &ldap.Entry{}, fmt.Errorf("%w: %d entries of the directory match %s", errWrongCredentials, len(found), filter)
	}
	return found[0], nil
}

func (d *directory) searchAll(conn *ldap.Conn, filter string) ([]*ldap.Entry, error) {
	attributes := d.settings.GroupAttributes
	if d.settings.NestedGroups {
		attributes = []string{"1.1"} // only the names of the entries
	}
	found, err := conn.Search(ldap.NewSearchRequest(d.settings.SearchBase, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, int(d.settings.ReadTimeout.Seconds()), false, filter, attributes, nil))
	if err != nil {
		return nil, failedDirectory(err)
	}
	if len(found.Referrals) != 0 && strings.EqualFold(d.settings.Referral, "throw") {
		return nil, fmt.Errorf("%w: the directory refers to %s", errAuthProviderFailed, strings.Join(found.Referrals, ", "))
	}
	return found.Entries, nil
}

// readGroups reads the name of the entry of a user, and the groups.
func (d *directory) readGroups(conn *ldap.Conn, principal string) (*externalLogin, error) {
	entry, err := d.search(conn, strings.ReplaceAll(d.settings.UserFilter, "{0}", ldap.EscapeFilter(principal)))
	if err != nil {
		return nil, err
	}
	login := &externalLogin{id: entry.DN}
	if d.settings.NestedGroups {
		groups, err := d.searchAll(conn, strings.ReplaceAll(d.settings.NestedFilter, "{0}", ldap.EscapeFilter(entry.DN)))
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			login.groups = append(login.groups, group.DN)
		}
	} else {
		for _, attribute := range d.settings.GroupAttributes {
			login.groups = append(login.groups, entry.GetEqualFoldAttributeValues(attribute)...)
		}
	}
	if d.settings.PermittedGroup != "" && !slices.ContainsFunc(login.groups, func(group string) bool { return sameEntry(group, d.settings.PermittedGroup) }) {
		return nil, fmt.Errorf("%w: the user is not in the group %s", errWrongCredentials, d.settings.PermittedGroup)
	}
	return login, nil
}

// roles returns the roles that the settings give to groups.
func (d *directory) roles(groups []string) []string {
	var roles []string
	for _, group := range slices.Sorted(maps.Keys(d.settings.Mapping)) {
		if slices.ContainsFunc(groups, func(one string) bool { return sameEntry(one, group) }) {
			roles = appendUniqueRoleNames(roles, d.settings.Mapping[group]...)
		}
	}
	return roles
}

// escapedIn returns a name for a template, which can be one for a distinguished
// name or for another kind of name such as {0}@example.com.
func escapedIn(template, principal string) string {
	if strings.Contains(template, "=") {
		return ldap.EscapeDN(principal)
	}
	return principal
}

// sameEntry compares distinguished names, and other names such as a gidNumber.
func sameEntry(a, b string) bool {
	first, err := ldap.ParseDN(a)
	if err != nil {
		return strings.EqualFold(a, b)
	}
	second, err := ldap.ParseDN(b)
	return err == nil && first.EqualFold(second)
}
