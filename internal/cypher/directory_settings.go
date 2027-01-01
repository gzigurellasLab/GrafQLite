package cypher

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const directorySettings = "dbms.security.ldap."

var (
	aUserTemplate = validValues{"A string that has {0} at the place of the user.", func(value string) bool { return strings.Contains(value, "{0}") }}
	anAttribute   = validValues{"The name of an attribute: letters, digits, and hyphens.", regexp.MustCompile(`^[A-Za-z0-9-]*$`).MatchString}
	notEmpty      = validValues{"A string that is not empty.", func(value string) bool { return value != "" }}
)

var allDirectorySettings = []setting{
	{name: directorySettings + "authentication.attribute", value: "samaccountname", valid: anAttribute, dynamic: true, used: true,
		description: "The attribute that has the name with which a user logs in, if authentication.search_for_attribute is true."},
	{name: directorySettings + "authentication.cache_enabled", value: "true", valid: aBoolean, accepted: true,
		description: "Whether the server remembers passwords for a time. GrafQLite never does, and asks the directory about each login."},
	{name: directorySettings + "authentication.mechanism", value: "simple", valid: oneOf("simple", "DIGEST-MD5"), used: true,
		description: "How the server sends the password of a user to the directory."},
	{name: directorySettings + "authentication.search_for_attribute", value: "false", valid: aBoolean, used: true,
		description: "Whether the server finds the entry of a user with a search by the system account, and not with authentication.user_dn_template."},
	{name: directorySettings + "authentication.user_dn_template", value: "uid={0},ou=users,dc=example,dc=com", valid: aUserTemplate, dynamic: true, used: true,
		description: "The name of a user in the directory, with {0} for the name with which the user logs in."},
	{name: directorySettings + "authorization.access_permitted_group", valid: aText, dynamic: true, used: true,
		description: "The group whose members can log in. Without it, every user of the directory can."},
	{name: directorySettings + "authorization.group_membership_attributes", value: "memberOf", valid: someTexts, dynamic: true, used: true,
		description: "The attributes of a user that have the groups."},
	{name: directorySettings + "authorization.group_to_role_mapping", valid: aRoleMapping, dynamic: true, used: true,
		description: `The roles of each group, such as "cn=staff,dc=example,dc=com"=reader;"cn=it,dc=example,dc=com"=admin.`},
	{name: directorySettings + "authorization.nested_groups_enabled", value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Whether a search finds the groups, and not the attributes of the user."},
	{name: directorySettings + "authorization.nested_groups_search_filter", value: "(&(objectclass=group)(member:1.2.840.113556.1.4.1941:={0}))", valid: aText, dynamic: true, used: true,
		description: "The filter of that search, with {0} for the entry of the user. The default one is for Active Directory."},
	{name: directorySettings + "authorization.system_password", valid: aText, secret: true, used: true,
		description: "The password of the system account."},
	{name: directorySettings + "authorization.system_username", valid: aText, used: true,
		description: "The system account, which can read all users and groups in the directory."},
	{name: directorySettings + "authorization.use_system_account", value: "false", valid: aBoolean, used: true,
		description: "Whether the system account reads the groups of a user, and not the user. The server can then read them again without a new login."},
	{name: directorySettings + "authorization.user_search_base", value: "ou=users,dc=example,dc=com", valid: notEmpty, dynamic: true, used: true,
		description: "The entry of the directory under which the server searches for users and groups."},
	{name: directorySettings + "authorization.user_search_filter", value: "(&(objectClass=*)(uid={0}))", valid: aText, dynamic: true, used: true,
		description: "The filter that finds a user, with {0} for the name with which the user logs in."},
	{name: directorySettings + "connection_timeout", value: "30s", valid: aDuration("", 0), used: true,
		description: "How long the server waits for a connection to the directory. 0 stands for no limit."},
	{name: directorySettings + "host", value: "localhost", valid: aText, used: true,
		description: "The address of the directory, such as ldaps://ldap.example.com:636. The default protocol is ldap."},
	{name: directorySettings + "read_timeout", value: "30s", valid: aDuration("", 0), used: true,
		description: "How long the server waits for an answer of the directory. 0 stands for no limit."},
	{name: directorySettings + "referral", value: "follow", valid: oneOf("follow", "ignore", "throw"), used: true,
		description: "What happens if the directory refers to another one: throw refuses the login. GrafQLite does not ask other directories, so that follow is as ignore."},
	{name: directorySettings + "use_starttls", value: "false", valid: aBoolean, used: true,
		description: "Whether the server encrypts a connection to an address with the protocol ldap."},
}

// Directory says how the server asks an LDAP directory about users. {0} in the
// texts stands for the user.
type Directory struct {
	Host, Mechanism, Referral               string
	StartTLS                                bool
	ConnectTimeout, ReadTimeout             time.Duration
	UserTemplate, UserAttribute, SearchBase string
	SearchForUser, UseSystemAccount         bool
	SystemUser, SystemPassword              string
	UserFilter, NestedFilter                string
	GroupAttributes                         []string
	NestedGroups                            bool
	PermittedGroup                          string
	Mapping                                 map[string][]string // the roles of the groups
	givesRoles                              bool
}

// NeedsGroups reports whether the groups of a user matter.
func (d *Directory) NeedsGroups() bool { return d.givesRoles || d.PermittedGroup != "" }

// CurrentDirectory returns the settings of the directory.
func CurrentDirectory() (*Directory, error) {
	text := func(name string) string { return settingNamed(directorySettings + name).current() }
	isTrue := func(name string) bool { return strings.EqualFold(text(name), "true") }
	directory := &Directory{
		Host: text("host"), Mechanism: text("authentication.mechanism"), Referral: text("referral"), StartTLS: isTrue("use_starttls"),
		ConnectTimeout: durationSetting(directorySettings + "connection_timeout"), ReadTimeout: durationSetting(directorySettings + "read_timeout"),
		UserTemplate: text("authentication.user_dn_template"), UserAttribute: text("authentication.attribute"), SearchBase: text("authorization.user_search_base"),
		SearchForUser: isTrue("authentication.search_for_attribute"), UseSystemAccount: isTrue("authorization.use_system_account"),
		SystemUser: text("authorization.system_username"), SystemPassword: text("authorization.system_password"),
		UserFilter: text("authorization.user_search_filter"), NestedFilter: text("authorization.nested_groups_search_filter"),
		GroupAttributes: namesIn(text("authorization.group_membership_attributes")), NestedGroups: isTrue("authorization.nested_groups_enabled"),
		PermittedGroup: text("authorization.access_permitted_group"),
		givesRoles:     slices.Contains(CurrentLoginProviders().Authorization, "ldap"),
	}
	if (directory.SearchForUser || directory.UseSystemAccount) && (directory.SystemUser == "" || directory.SystemPassword == "") {
		return nil, fmt.Errorf("the system account needs %[1]sauthorization.system_username and %[1]sauthorization.system_password", directorySettings)
	}
	if directory.StartTLS && strings.HasPrefix(strings.ToLower(directory.Host), "ldaps:") {
		return nil, errors.New("use_starttls is for the protocol ldap, and the host has ldaps")
	}
	mapping, err := ParseRoleMapping(text("authorization.group_to_role_mapping"))
	directory.Mapping = mapping
	return directory, err
}
