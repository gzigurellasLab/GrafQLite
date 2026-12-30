package boltserver

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"reflect"
	"regexp"
	"sort"
)

const privilegeQuotedName = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[A-Za-z_*][A-Za-z0-9_*?-]*)(?:\.(?:\x60(?:[^\x60]|\x60\x60)+\x60|[A-Za-z_*][A-Za-z0-9_*?-]*))*`
const adminIdentifier = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[A-Za-z_][A-Za-z0-9_]*)`
const adminQualifiedIdentifier = adminIdentifier + `(?:\.` + adminIdentifier + `)?`
const databaseWaitClause = `(?:\s+(?:WAIT(?:\s+[0-9]+(?:\s+SEC(?:OND(?:S)?)?)?)?|NOWAIT))?`

var (
	createDatabaseTopologyOptionsRE = regexp.MustCompile(`(?is)^\s*CREATE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?\s+(?:SET\s+)?TOPOLOGY\s+([0-9]+)\s+PRIMAR(?:Y|IES)(?:\s+([0-9]+)\s+SECONDAR(?:Y|IES))?\s+OPTIONS\s*\{(.*)\}(?:\s+(WAIT(?:\s+[0-9]+(?:\s+SEC(?:OND(?:S)?)?)?)?|NOWAIT))?\s*;?\s*$`)
	createOrReplaceDatabaseRE       = regexp.MustCompile(`(?is)^\s*CREATE\s+OR\s+REPLACE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(?:SET\s+)?DEFAULT\s+LANGUAGE\s+CYPHER\s+(5|25))?(?:\s+(?:SET\s+)?TOPOLOGY\s+([0-9]+)\s+PRIMAR(?:Y|IES)(?:\s+([0-9]+)\s+SECONDAR(?:Y|IES))?)?(?:\s+OPTIONS\s*\{(.*?)\})?` + databaseWaitClause + `\s*;?\s*$`)
	createDatabaseRE                = regexp.MustCompile(`(?is)^\s*CREATE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?(?:\s+OPTIONS\s*\{(.*?)\})?(?:\s+(?:SET\s+)?TOPOLOGY\s+([0-9]+)\s+PRIMAR(?:Y|IES)(?:\s+([0-9]+)\s+SECONDAR(?:Y|IES))?)?` + databaseWaitClause + `\s*;?\s*$`)
	alterDatabaseTopologyRE         = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+(` + adminIdentifier + `)\s+(IF\s+EXISTS\s+)?SET\s+TOPOLOGY\s+([0-9]+)\s+PRIMAR(?:Y|IES)(?:\s+([0-9]+)\s+SECONDAR(?:Y|IES))?` + databaseWaitClause + `\s*;?\s*$`)
	createCompositeRE               = regexp.MustCompile(`(?is)^\s*CREATE\s+COMPOSITE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?(?:\s+(?:SET\s+)?DEFAULT\s+LANGUAGE\s+CYPHER\s+(5|25))?(?:\s+OPTIONS\s*\{\s*\})?` + databaseWaitClause + `\s*;?\s*$`)
	createOrReplaceCompositeRE      = regexp.MustCompile(`(?is)^\s*CREATE\s+OR\s+REPLACE\s+COMPOSITE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(?:SET\s+)?DEFAULT\s+LANGUAGE\s+CYPHER\s+(5|25))?(?:\s+OPTIONS\s*\{\s*\})?` + databaseWaitClause + `\s*;?\s*$`)
	dropCompositeRE                 = regexp.MustCompile(`(?is)^\s*DROP\s+COMPOSITE\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?(?:\s+(CASCADE\s+ALIASES))?` + databaseWaitClause + `\s*;?\s*$`)
	startDatabaseRE                 = regexp.MustCompile(`(?is)^\s*START\s+DATABASE\s+(` + adminIdentifier + `)` + databaseWaitClause + `\s*;?\s*$`)
	stopDatabaseRE                  = regexp.MustCompile(`(?is)^\s*STOP\s+DATABASE\s+(` + adminIdentifier + `)` + databaseWaitClause + `\s*;?\s*$`)
	dropDatabaseRE                  = regexp.MustCompile(`(?is)^\s*DROP\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?(?:\s+(RESTRICT|CASCADE\s+ALIASES))?(?:\s+(DUMP|DESTROY)(?:\s+DATA)?)?` + databaseWaitClause + `\s*;?\s*$`)
	createAliasRE                   = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?ALIAS\s+(` + adminQualifiedIdentifier + `)\s+FOR\s+DATABASE\s+(` + adminIdentifier + `)(?:\s+PROPERTIES\s+(\{.*\}))?\s*;?\s*$`)
	createOIDCRemoteAliasRE         = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?ALIAS\s+(` + adminQualifiedIdentifier + `)\s+FOR\s+DATABASE\s+(` + adminIdentifier + `)\s+AT\s+(?:'((?:''|[^'])*)'|"((?:""|[^"])*)")\s+OIDC\s+CREDENTIAL\s+FORWARDING(.*)\s*;?\s*$`)
	createRemoteAliasRE             = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:OR\s+REPLACE\s+)?ALIAS\s+(` + adminQualifiedIdentifier + `)\s+FOR\s+DATABASE\s+(` + adminIdentifier + `)\s+AT\s+(?:'((?:''|[^'])*)'|"((?:""|[^"])*)")\s+USER\s+(` + adminIdentifier + `)\s+PASSWORD\s+'((?:''|[^'])*)'(.*)\s*;?\s*$`)
	alterAliasRE                    = regexp.MustCompile(`(?is)^\s*ALTER\s+ALIAS\s+(` + adminQualifiedIdentifier + `)(?:\s+(IF\s+EXISTS))?\s+SET\s+DATABASE(?:\s+TARGET\s+(` + adminIdentifier + `)(?:\s+AT\s+(?:'((?:''|[^'])*)'|"((?:""|[^"])*)"))?)?(?:\s+USER\s+(` + adminIdentifier + `))?(?:\s+PASSWORD\s+'((?:''|[^'])*)')?(.*)\s*;?\s*$`)
	dropAliasRE                     = regexp.MustCompile(`(?is)^\s*DROP\s+ALIAS\s+(` + adminQualifiedIdentifier + `)(\s+IF\s+EXISTS)?(?:\s+FOR\s+DATABASE)?\s*;?\s*$`)
	createServerRE                  = regexp.MustCompile(`(?is)^\s*CREATE\s+SERVER\s+'((?:''|[^'])+)'(?:\s+ADDRESS\s+'((?:''|[^'])+)')?\s*;?\s*$`)
	createServerOptionsRE           = regexp.MustCompile(`(?is)^\s*CREATE\s+SERVER\s+'((?:''|[^'])+)'\s+OPTIONS\s*\{(.*)\}\s*;?\s*$`)
	enableServerRE                  = regexp.MustCompile(`(?is)^\s*ENABLE\s+SERVER\s+'((?:''|[^'])+)'(?:\s+OPTIONS\s*\{(.*)\})?\s*;?\s*$`)
	alterServerRE                   = regexp.MustCompile(`(?is)^\s*ALTER\s+SERVER\s+'((?:''|[^'])+)'\s+SET\s+OPTIONS\s*\{(.*)\}\s*;?\s*$`)
	renameServerRE                  = regexp.MustCompile(`(?is)^\s*RENAME\s+SERVER\s+'((?:''|[^'])+)'\s+TO\s+'((?:''|[^'])+)'\s*;?\s*$`)
	dropServerRE                    = regexp.MustCompile(`(?is)^\s*DROP\s+SERVER\s+'((?:''|[^'])+)'\s*;?\s*$`)
	reallocateDatabasesRE           = regexp.MustCompile(`(?is)^\s*(DRYRUN\s+)?REALLOCATE\s+DATABASES?\s*;?\s*$`)
	deallocateServersRE             = regexp.MustCompile(`(?is)^\s*(DRYRUN\s+)?DEALLOCATE\s+DATABASES?\s+FROM\s+SERVERS?\s+(.+?)\s*;?\s*$`)
	alterAccessRE                   = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+(` + adminIdentifier + `)\s+(?:IF\s+EXISTS\s+)?SET\s+ACCESS\s+(READ\s+ONLY|READ\s+WRITE)` + databaseWaitClause + `\s*;?\s*$`)
	alterDefaultLanguageRE          = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+(` + adminIdentifier + `)\s+(IF\s+EXISTS\s+)?SET\s+DEFAULT\s+LANGUAGE\s+CYPHER\s+(5|25)` + databaseWaitClause + `\s*;?\s*$`)
	alterDatabaseOptionRE           = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+(` + adminIdentifier + `)\s+(IF\s+EXISTS\s+)?SET\s+OPTION\s+([A-Za-z_][A-Za-z0-9_]*)\s+(?:'((?:''|[^'])*)'|"((?:""|[^"])*)")` + databaseWaitClause + `\s*;?\s*$`)
	removeDatabaseOptionRE          = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+(` + adminIdentifier + `)\s+(IF\s+EXISTS\s+)?REMOVE\s+OPTION\s+([A-Za-z_][A-Za-z0-9_]*)` + databaseWaitClause + `\s*;?\s*$`)
	showUsersRE                     = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s*;?\s*$`)
	showUsersAsCommandsRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS?(?:\s+WITH\s+AUTH)?\s+AS\s+COMMANDS?(?:(?:\s+YIELD|\s+WHERE)\b.*)?\s*;?\s*$`)
	showUsersWithAuthRE             = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s+WITH\s+AUTH(?:\s+YIELD\b.*)?\s*;?\s*$`)
	showSettingsRE                  = regexp.MustCompile(`(?is)^\s*SHOW\s+SETTINGS?\b`)
	showUsersPipelineRE             = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s+YIELD\b`)
	showCurrentUserRE               = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s*;?\s*$`)
	showCurrentUserPipeRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s+YIELD\b`)
	createUserRE                    = regexp.MustCompile(`(?is)^\s*CREATE\s+(OR\s+REPLACE\s+)?USER\s+(` + adminIdentifier + `)\s*(IF\s+NOT\s+EXISTS\s*)?(.*?)\s*;?\s*$`)
	createUserTagsRE                = regexp.MustCompile(`(?is)\bSET\s+TAGS?\s+(\$[A-Za-z_][A-Za-z0-9_]*|'(?:''|[^'])*'|\[[^\]]*\])`)
	alterUserAuthRE                 = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)\s+SET\s+AUTH\s+'((?:''|[^'])*)'\s*\{(.*)\}\s*;?\s*$`)
	alterUserRemoveAuthRE           = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+` + adminIdentifier + `(?:\s+IF\s+EXISTS)?\s+REMOVE\s+(?:ALL\s+)?AUTH\b`)
	oidcUserIDRE                    = regexp.MustCompile(`(?is)^\s*SET\s+ID\s+'((?:''|[^'])*)'\s*$`)
	oidcUserAuthRE                  = regexp.MustCompile(`(?is)\bSET\s+AUTH\s+'(oidc(?::[A-Za-z][A-Za-z0-9_.-]*)?)'\s*\{\s*SET\s+ID\s+'((?:''|[^'])*)'\s*\}`)
	alterUserPasswordRE             = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)\s+SET\s+PASSWORD\s+'([^']*)'(?:\s+CHANGE\s+(REQUIRED|NOT\s+REQUIRED))?\s*;?\s*$`)
	alterUserStatusRE               = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)\s+SET\s+STATUS\s+(ACTIVE|SUSPENDED)\s*;?\s*$`)
	alterUserHomeRE                 = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)(\s+IF\s+EXISTS)?\s+(?:SET\s+HOME\s+DATABASE\s+(` + adminIdentifier + `)|REMOVE\s+HOME\s+DATABASE)\s*;?\s*$`)
	alterUserRE                     = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?(?:\s+(.+?))?\s*;?\s*$`)
	showHomeDatabaseRE              = regexp.MustCompile(`(?is)^\s*SHOW\s+HOME\s+DATABASE(?:\s*;)?\s*$`)
	alterCurrentUserRE              = regexp.MustCompile(`(?is)^\s*ALTER\s+CURRENT\s+USER\s+SET\s+PASSWORD\s+FROM\s+(.+?)\s*;?\s*$`)
	dropUserRE                      = regexp.MustCompile(`(?is)^\s*DROP\s+USER\s+(` + adminIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	renameUserRE                    = regexp.MustCompile(`(?is)^\s*RENAME\s+USER\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s+TO\s+(` + adminIdentifier + `)\s*;?\s*$`)
	grantRoleRE                     = regexp.MustCompile(`(?is)^\s*GRANT\s+ROLES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+TO\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	revokeRoleRE                    = regexp.MustCompile(`(?is)^\s*REVOKE\s+ROLES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+FROM\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	createRoleRE                    = regexp.MustCompile(`(?is)^\s*CREATE\s+ROLE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?(?:\s+AS\s+COPY\s+OF\s+(` + adminIdentifier + `))?\s*;?\s*$`)
	createImmutableRoleRE           = regexp.MustCompile(`(?is)^\s*CREATE\s+IMMUTABLE\s+ROLE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?(?:\s+AS\s+COPY\s+OF\s+(` + adminIdentifier + `))?\s*;?\s*$`)
	createReplaceRoleRE             = regexp.MustCompile(`(?is)^\s*CREATE\s+OR\s+REPLACE\s+(IMMUTABLE\s+)?ROLE\s+(` + adminIdentifier + `)(?:\s+AS\s+COPY\s+OF\s+(` + adminIdentifier + `))?\s*;?\s*$`)
	dropRoleRE                      = regexp.MustCompile(`(?is)^\s*DROP\s+ROLE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s*;?\s*$`)
	renameRoleRE                    = regexp.MustCompile(`(?is)^\s*RENAME\s+ROLE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s+TO\s+(` + adminIdentifier + `)\s*;?\s*$`)
	privilegeRE                     = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+(GRAPHS?|DATABASES?)\s+(` + privilegeQuotedName + `(?:\s*,\s*` + privilegeQuotedName + `)*)(?:\s+(ELEMENTS?|NODES?|RELATIONSHIPS?)\s+((?:` + privilegeQuotedName + `)(?:\s*,\s*` + privilegeQuotedName + `)*))?\s+(TO|FROM)\s+(` + privilegeQuotedName + `(?:\s*,\s*` + privilegeQuotedName + `)*)\s*;?\s*$`)
	privilegePatternRE              = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+GRAPHS?\s+(` + privilegeQuotedName + `(?:\s*,\s*` + privilegeQuotedName + `)*)\s+FOR\s+\(\s*([A-Za-z_][A-Za-z0-9_]*)?\s*(?::\s*(` + privilegeQuotedName + `(?:\s*\|\s*` + privilegeQuotedName + `)*))?\s*(\{[^{}]*\})?\s*\)(?:\s+WHERE\s+(.+?))?\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	privilegeRelationshipPatternRE  = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+GRAPHS?\s+(` + privilegeQuotedName + `(?:\s*,\s*` + privilegeQuotedName + `)*)\s+FOR\s+\(\s*([A-Za-z_][A-Za-z0-9_]*)?\s*(?::\s*(` + privilegeQuotedName + `(?:\s*\|\s*` + privilegeQuotedName + `)*))?\s*\)(<-|-)\[\s*([A-Za-z_][A-Za-z0-9_]*)?\s*(?::\s*(` + privilegeQuotedName + `(?:\s*\|\s*` + privilegeQuotedName + `)*))?\s*(\{[^{}]*\})?\s*\](->|-)\s*\(\s*([A-Za-z_][A-Za-z0-9_]*)?\s*(?::\s*(` + privilegeQuotedName + `(?:\s*\|\s*` + privilegeQuotedName + `)*))?\s*\)(?:\s+WHERE\s+(.+?))?\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	privilegePathRE                 = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+GRAPHS?\s+(` + privilegeQuotedName + `(?:\s*,\s*` + privilegeQuotedName + `)*)\s+FOR\s+(.+?)\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	privilegeImmutableRevokeRE      = regexp.MustCompile(`(?is)^(\s*REVOKE)\s+IMMUTABLE\s+(GRANT|DENY)\b`)
	privilegeHomePatternScopeRE     = regexp.MustCompile(`(?is)^(\s*(?:GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+.+?)\s+ON\s+HOME\s+GRAPH(\s+FOR\b.*)$`)
	privilegeHomeRE                 = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+HOME\s+(GRAPH|DATABASE)\s*(?:\s+(ELEMENTS?|NODES?|RELATIONSHIPS?)\s+((?:` + privilegeQuotedName + `)(?:\s*,\s*` + privilegeQuotedName + `)*))?\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	privilegeDBMSRE                 = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+(.+?)\s+ON\s+DBMS\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	privilegeLoadRE                 = regexp.MustCompile(`(?is)^\s*(GRANT|DENY|REVOKE(?:\s+(?:GRANT|DENY))?)\s+((?:IMMUTABLE\s+)?LOAD)\s+ON\s+(ALL\s+DATA|CIDR\s+(?:'((?:''|[^'])*)'|"((?:""|[^"])*)"))\s+(TO|FROM)\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	showRolesRE                     = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|POPULATED)\s+)?ROLES?(?:\s+WITH\s+(USERS?|AUTH\s+RULES?))?(?:\s+AS\s+COMMANDS?)?(?:(?:\s+YIELD|\s+WHERE)\b.*)?\s*;?\s*$`)
	showPrivilegesRE                = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:ALL\s+)?(?:ROLES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+)?PRIVILEGES(?:\s+AS\s+(?:REVOKE\s+)?COMMANDS?)?(?:(?:\s+YIELD|\s+WHERE)\b.*)?\s*;?\s*$`)
	showUserPrivilegesRE            = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS?\s+(?:PRIVILEGES?|(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+PRIVILEGES?)(?:\s+AS\s+(?:REVOKE\s+)?COMMANDS?)?(?:\s+YIELD\b.*)?\s*;?\s*$`)
	showSupportedPrivilegesRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+SUPPORTED\s+PRIVILEGES?(?:(?:\s+YIELD|\s+WHERE)\b.*)?\s*;?\s*$`)
	showAuthRulePrivilegesRE        = regexp.MustCompile(`(?is)^\s*SHOW\s+AUTH\s+RULES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+PRIVILEGES?(?:\s+AS\s+(REVOKE\s+)?COMMANDS?)?(?:\s+YIELD\b.*)?\s*;?\s*$`)
	createAuthRuleRE                = regexp.MustCompile(`(?is)^\s*CREATE\s+(OR\s+REPLACE\s+)?AUTH\s+RULE\s+(` + adminIdentifier + `)(?:\s+(IF\s+NOT\s+EXISTS))?\s+SET\s+CONDITION\s+(.+?)(?:\s+SET\s+ENABLED\s+(TRUE|FALSE))?\s*;?\s*$`)
	alterAuthRuleRE                 = regexp.MustCompile(`(?is)^\s*ALTER\s+AUTH\s+RULE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s+(.+?)\s*;?\s*$`)
	dropAuthRuleRE                  = regexp.MustCompile(`(?is)^\s*DROP\s+AUTH\s+RULE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s*;?\s*$`)
	renameAuthRuleRE                = regexp.MustCompile(`(?is)^\s*RENAME\s+AUTH\s+RULE\s+(` + adminIdentifier + `)(?:\s+(IF\s+EXISTS))?\s+TO\s+(` + adminIdentifier + `)\s*;?\s*$`)
	showAuthRulesRE                 = regexp.MustCompile(`(?is)^\s*SHOW\s+AUTH\s+RULES?(?:\s+AS\s+COMMANDS?)?(?:(?:\s+YIELD|\s+WHERE)\b.*)?\s*;?\s*$`)
	showAliasForDatabaseRE          = regexp.MustCompile(`(?is)^\s*SHOW\s+ALIAS(?:ES)?\s*(?:([A-Za-z_][A-Za-z0-9_]*)\s+)?FOR\s+DATABASES?\b(.*)$`)
	showDatabaseCommandRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:DATABASES?|DEFAULT\s+DATABASE)\b(.*)$`)
	grantRoleToAuthRuleRE           = regexp.MustCompile(`(?is)^\s*GRANT\s+ROLES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+TO\s+AUTH\s+RULES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	revokeRoleFromAuthRuleRE        = regexp.MustCompile(`(?is)^\s*REVOKE\s+ROLES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s+FROM\s+AUTH\s+RULES?\s+(` + adminIdentifier + `(?:\s*,\s*` + adminIdentifier + `)*)\s*;?\s*$`)
	alterUsersTagsRE                = regexp.MustCompile(`(?is)^\s*ALTER\s+USERS\s+((?:` + adminIdentifier + `)(?:\s*,\s*` + adminIdentifier + `)*)(?:\s+(IF\s+EXISTS))?\s+((?:(?:SET|ADD|REMOVE)\s+TAGS?\b|REMOVE\s+ALL\s+TAGS?\b).*)\s*;?\s*$`)
	alterUserTagsRE                 = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+(` + adminIdentifier + `)\s+((?:(?:SET|ADD|REMOVE)\s+TAGS?\b|REMOVE\s+ALL\s+TAGS?\b).*)\s*;?\s*$`)
	showFunctionsExecutableRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?\s+EXECUTABLE(?:\s+BY\s+(CURRENT\s+USER|[A-Za-z_][A-Za-z0-9_]*))?(?:\s+YIELD\b.*)?\s*;?\s*$`)
	showProceduresExecutableRE      = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?\s+EXECUTABLE(?:\s+BY\s+(CURRENT\s+USER|[A-Za-z_][A-Za-z0-9_]*))?(?:\s+YIELD\b.*)?\s*;?\s*$`)
	showFunctionsRE                 = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?(?:\s+YIELD\b.*|\s+WHERE\b.*)?\s*;?\s*$`)
	showProceduresRE                = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?(?:\s+YIELD\b.*|\s+WHERE\b.*)?\s*;?\s*$`)
	adminQueryRE                    = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+(?:(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?\s+EXECUTABLE|(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?\s+EXECUTABLE|SUPPORTED\s+PRIVILEGES?|AUTH\s+RULES?|DEFAULT\s+DATABASE|DATABASES?|HOME\s+DATABASE|ALIAS(?:ES)?|FUNCTIONS?|PROCEDURES|TRANSACTIONS|CURRENT\s+USER|USERS|USER[S]?\s+(?:[A-Za-z_][A-Za-z0-9_]*\s+)?PRIVILEGES?|ROLES|PRIVILEGES|SERVERS|SETTINGS?|INDEXES|(?:RANGE|TEXT|POINT|LOOKUP|FULLTEXT|VECTOR)\s+INDEXES|CONSTRAINTS|CURRENT\s+GRAPH\s+TYPE)|TERMINATE\s+TRANSACTIONS?|(?:START|STOP)\s+DATABASE|(?:CREATE|ENABLE|ALTER|DROP|RENAME)\s+SERVER|(?:CREATE|ALTER|DROP|RENAME)\s+AUTH\s+RULE|RENAME\s+(?:ROLE|USER)|(?:DRYRUN\s+)?(?:REALLOCATE|DEALLOCATE)\s+DATABASE|ALTER\s+CURRENT\s+GRAPH\s+TYPE|CREATE\s+OR\s+REPLACE\s+(?:(?:IMMUTABLE\s+)?ROLE|(?:COMPOSITE\s+)?DATABASE|ALIAS|USER)|CREATE\s+IMMUTABLE\s+ROLE|(?:CREATE|DROP|ALTER)\s+(?:COMPOSITE\s+DATABASE|DATABASE|ALIAS|(?:RANGE|TEXT|POINT|LOOKUP)\s+INDEX|INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX|USER|ROLE)|ALTER\s+USERS\b|ALTER\s+USER\b|(?:GRANT|DENY|REVOKE)\s+)`)
	adminCypherPrefixRE             = regexp.MustCompile(`(?is)^\s*CYPHER\s+(?:5|25)(?:\s+[A-Za-z_][A-Za-z0-9_]*\s*=\s*[A-Za-z0-9_.-]+)*\s+`)
	showIndexQueryRE                = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|FULLTEXT|LOOKUP|POINT|RANGE|TEXT|VECTOR)\s+)?INDEX(?:ES)?\b`)
	showConstraintQueryRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|NODE(?:\s+PROPERTY)?\s+UNIQUE(?:NESS)?|REL(?:ATIONSHIP)?\s+(?:PROPERTY\s+)?UNIQUE(?:NESS)?|(?:PROPERTY\s+)?UNIQUE(?:NESS)?|NODE(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|REL(?:ATIONSHIP)?(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|(?:PROPERTY\s+)?EXIST(?:ENCE)?|NODE\s+PROPERTY\s+TYPE|REL(?:ATIONSHIP)?\s+PROPERTY\s+TYPE|PROPERTY\s+TYPE|NODE\s+KEY|REL(?:ATIONSHIP)?\s+KEY|KEY)\s+)?CONSTRAINTS?\b`)
	unsupportedTopologyRE           = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+SERVERS|(?:CREATE|ENABLE|ALTER|DROP|RENAME)\s+SERVER|(?:REALLOCATE|DEALLOCATE)\s+DATABASE)\b`)
	showServerSingularRE            = regexp.MustCompile(`(?is)^(\s*SHOW\s+)SERVER(\s|;|$)`)
	showServersWhereRE              = regexp.MustCompile(`(?is)^\s*SHOW\s+SERVERS\s+WHERE\s+(.+?)\s*;?\s*$`)
	schemaAdminQueryRE              = regexp.MustCompile(`(?is)^\s*(?:CREATE|DROP|ALTER)\s+(?:(?:RANGE|TEXT|POINT|LOOKUP)\s+)?INDEX|^\s*(?:CREATE|DROP|ALTER)\s+(?:CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX)|^\s*ALTER\s+CURRENT\s+GRAPH\s+TYPE`)
	schemaShowQueryRE               = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|FULLTEXT|LOOKUP|POINT|RANGE|TEXT|VECTOR)\s+)?INDEX(?:ES)?|^\s*SHOW\s+(?:CONSTRAINTS|CURRENT\s+GRAPH\s+TYPE)`)
	terminateTransactionsRE         = regexp.MustCompile(`(?is)^\s*TERMINATE\s+TRANSACTIONS?\s+(.+?)\s*;?\s*$`)
)

func unquoteAdminIdentifier(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '`' && value[len(value)-1] == '`' {
		return strings.ReplaceAll(value[1:len(value)-1], "``", "`")
	}
	return value
}

func normalizeAdminUser(value string) string {
	return strings.ToLower(unquoteAdminIdentifier(value))
}

func unquoteAdminQualifiedIdentifier(value string) string {
	var result strings.Builder
	for index := 0; index < len(value); {
		if value[index] != '`' {
			result.WriteByte(value[index])
			index++
			continue
		}
		index++
		for index < len(value) {
			if value[index] == '`' {
				if index+1 < len(value) && value[index+1] == '`' {
					result.WriteByte('`')
					index += 2
					continue
				}
				index++
				break
			}
			result.WriteByte(value[index])
			index++
		}
	}
	return result.String()
}

func isQualifiedAdminIdentifier(value string) bool {
	quoted := false
	for index := 0; index < len(value); index++ {
		if value[index] == '`' {
			if quoted && index+1 < len(value) && value[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if value[index] == '.' && !quoted {
			return true
		}
	}
	return false
}

func hasRole(cs *connState, wanted string) bool {
	for _, role := range cs.roles {
		if wanted == "writer" && strings.EqualFold(role, "writer") {
			return true
		}
		if strings.EqualFold(role, "writer") {
			continue
		}
		rank := func(name string) int {
			switch {
			case strings.EqualFold(name, "admin"):
				return 5
			case strings.EqualFold(name, "architect"):
				return 4
			case strings.EqualFold(name, "publisher"):
				return 3
			case strings.EqualFold(name, "editor"):
				return 2
			case strings.EqualFold(name, "reader"):
				return 1
			default:
				return 0
			}
		}
		if (wanted == "writer" && rank(role) >= 2) || (wanted != "writer" && rank(role) >= rank(wanted)) {
			return true
		}
	}
	return false
}

func hasSchemaManagementRole(cs *connState) bool {
	for _, role := range cs.roles {
		if strings.EqualFold(role, "admin") || strings.EqualFold(role, "architect") {
			return true
		}
	}
	return false
}

func hasReadRole(cs *connState) bool {
	return hasRole(cs, "reader") || hasRole(cs, "writer")
}

// hasGraphReadGrant reports whether the principal has any positive graph-read
// capability on the selected graph. Scoped traversal grants intentionally
// count here: entityAccessFilter and entityPropertyAccessFilter enforce their
// selectors per candidate, so a query outside a grant's label/type scope must
// return no visible entities rather than fail before those filters run.
func (s *Server) hasGraphReadGrant(cs *connState, graphName string, requirements []privilegeRequirement) bool {
	if cs == nil {
		return false
	}
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()

	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(cs.principal)]; ok && strings.TrimSpace(user.HomeDatabase) != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
		graphName = s.manager.CanonicalName(graphName)
	}

	roles := append([]string(nil), cs.roles...)
	publicIncluded := false
	for _, role := range roles {
		if strings.EqualFold(role, "public") {
			publicIncluded = true
			break
		}
	}
	if !publicIncluded {
		roles = append(roles, "public")
	}
	for _, role := range roles {
		privileges, configured := s.rolePrivileges[strings.ToLower(role)]
		if strings.EqualFold(role, "public") && !configured {
			privileges = defaultPublicPrivileges()
		} else if builtinRole(role) {
			privileges = append(builtinRolePrivileges(role), privileges...)
		}
		for _, privilege := range privileges {
			if privilege.Scope != "GRAPH" || privilege.Effect != "GRANT" ||
				!privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) {
				continue
			}
			if privilege.Effect != "GRANT" || !privilegeActionCovers(privilege.Action, "TRAVERSE") {
				continue
			}
			if privilegeHasEntityAccessScope(privilege) {
				// A scoped TRAVERSE grant is enough to enter the query pipeline.
				// Entity and property filters then hide nonmatching rows and mask
				// unreadable values, including values used by predicates.
				return true
			}
		}
	}
	return false
}

func (s *Server) authorizeQuery(cs *connState, query string) error {
	return s.authorizeQueryWithParams(cs, query, nil)
}

func (s *Server) authorizeQueryWithParams(cs *connState, query string, params cypher.Params) error {
	// A server without an auth map is the historical embedded/unauthenticated
	// mode and intentionally keeps its previous behavior.
	if !s.authEnabled() {
		return nil
	}
	var commentErr error
	query, commentErr = cypher.StripComments(query)
	if commentErr != nil {
		return commentErr
	}
	query = showServerSingularRE.ReplaceAllString(query, `${1}SERVERS${2}`)
	userFunctionSource := query
	// Always create a server-owned parameter map so protocol-only policy hooks
	// (including database-name visibility) are installed even when the client
	// supplied no query parameters.
	if params == nil {
		params = cypher.Params{}
	}
	if _, ok := params[cypher.EntityPropertyWriteTrackerParam].(*cypher.EntityPropertyWriteTracker); !ok {
		params[cypher.EntityPropertyWriteTrackerParam] = cypher.NewEntityPropertyWriteTracker()
	}
	adminPrivilegeAuthorized := false
	showAdminContinuation := false
	if user, ok := s.lookupUser(cs.principal); ok {
		// Roles are mutable through GRANT/REVOKE ROLE. Refresh the connection
		// snapshot before every authorization decision so an already-open Bolt
		// session observes revocations and grants without reconnecting.
		cs.roles = append(cs.roles[:0], user.Roles...)
		if user.Suspended {
			return fmt.Errorf("user is suspended")
		}
		if user.PasswordChangeRequired && !alterCurrentUserRE.MatchString(query) {
			return fmt.Errorf("password change required")
		}
	}
	params[cypher.SchemaAuthorizerParam] = cypher.SchemaAuthorizer(func(database, action string) error {
		return s.authorizeSchemaChange(cs, database, action)
	})
	adminQuery := strings.TrimSpace(adminCypherPrefixRE.ReplaceAllString(query, ""))
	if command, ok := db.SchemaCommandText(query); ok {
		adminQuery = command
	}
	if err := validateShowCurrentUserPipeline(adminQuery); err != nil {
		return err
	}
	if adminQueryRE.MatchString(adminQuery) || createAuthRuleRE.MatchString(adminQuery) || showPrivilegesRE.MatchString(adminQuery) || showUserPrivilegesRE.MatchString(adminQuery) || showIndexQueryRE.MatchString(adminQuery) || showConstraintQueryRE.MatchString(adminQuery) {
		if requirement, ok := adminPrivilegeRequirement(adminQuery); ok {
			requirements := []privilegeRequirement{requirement}
			upper := strings.ToUpper(strings.TrimSpace(adminQuery))
			// A user may inspect their own current-user record without the
			// SHOW USER privilege; listing other users remains protected.
			if strings.HasPrefix(upper, "SHOW CURRENT USER") {
				requirements = nil
			}
			if strings.HasPrefix(upper, "SHOW TRANSACTIONS") {
				// Transaction visibility is enforced per row below. Every user may
				// inspect their own transactions without a SHOW TRANSACTION grant;
				// transactions owned by other users remain privilege-filtered.
				requirements = nil
			}
			if showUsersAsCommandsRE.MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"})
			}
			if createUserRE.MatchString(adminQuery) && createUserTagsRE.MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "SET USER METADATA"})
			}
			if match := createUserRE.FindStringSubmatch(adminQuery); len(match) > 1 && strings.TrimSpace(match[1]) != "" {
				// CREATE OR REPLACE USER deletes the existing account before
				// creating its replacement, so it requires both privileges.
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP USER"})
			}
			if match := createAuthRuleRE.FindStringSubmatch(adminQuery); len(match) > 1 && strings.TrimSpace(match[1]) != "" {
				// CREATE OR REPLACE AUTH RULE removes the old rule (including its
				// role assignments) before creating the replacement.
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP AUTH RULE"})
			}
			if alterUsersTagsRE.MatchString(adminQuery) {
				requirements = []privilegeRequirement{
					{Scope: "DBMS", Action: "ALTER USER"},
					{Scope: "DBMS", Action: "SET USER METADATA"},
				}
			}
			if match := dropDatabaseRE.FindStringSubmatch(adminQuery); len(match) > 3 && strings.EqualFold(strings.TrimSpace(match[3]), "CASCADE ALIASES") {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP ALIAS"})
			}
			if createReplaceRoleRE.MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP ROLE"})
			}
			if createOrReplaceDatabaseRE.MatchString(adminQuery) {
				match := createOrReplaceDatabaseRE.FindStringSubmatch(adminQuery)
				databaseName := normalizePrivilegeIdentifier(match[1])
				if s.manager != nil && s.manager.IsCompositeDatabase(databaseName) {
					requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP COMPOSITE DATABASE", Element: databaseName})
				} else {
					requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP DATABASE", Element: "*"})
				}
			}
			if strings.HasPrefix(upper, "CREATE OR REPLACE ALIAS ") {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP ALIAS"})
			}
			if match := createOrReplaceCompositeRE.FindStringSubmatch(adminQuery); match != nil {
				databaseName := normalizePrivilegeIdentifier(match[1])
				requirements = append(requirements, compositeReplacementDropRequirement(s.manager, databaseName))
			}
			if match := alterUserRE.FindStringSubmatch(adminQuery); match != nil {
				if changes, err := parseAlterUserOptionsForAuthorization(match[3]); err == nil {
					requirements = userAlterPrivilegeRequirements(changes)
				}
			}
			if isTagOnlyAlterUserCommand(adminQuery) {
				// Single-user tag mutations are governed by SET USER METADATA on
				// the tested Neo4j runtime. Match quoted and unquoted identifiers
				// identically; ALTER USERS batch mutations keep their own rule.
				requirements = []privilegeRequirement{{Scope: "DBMS", Action: "SET USER METADATA"}}
			}
			if showRolesRE.MatchString(adminQuery) && regexp.MustCompile(`(?is)\bWITH\s+USERS?\b`).MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"})
			}
			if showRolesRE.MatchString(adminQuery) && regexp.MustCompile(`(?is)\bWITH\s+AUTH\s+RULES?\b`).MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "SHOW AUTH RULE"})
			}
			if showAuthRulePrivilegesRE.MatchString(adminQuery) {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "SHOW AUTH RULE"})
			}
			if match := showUserPrivilegesRE.FindStringSubmatch(adminQuery); len(match) == 2 {
				showingOtherUser := false
				for _, name := range splitPrivilegeNames(match[1]) {
					if !strings.EqualFold(normalizePrivilegeIdentifier(name), cs.principal) {
						showingOtherUser = true
						break
					}
				}
				if showingOtherUser {
					requirements = []privilegeRequirement{
						{Scope: "DBMS", Action: "SHOW PRIVILEGE"},
						{Scope: "DBMS", Action: "SHOW USER"},
					}
				} else {
					// Neo4j allows a user to inspect their own privileges without
					// requiring either SHOW PRIVILEGE or SHOW USER.
					requirements = nil
				}
			}
			if strings.HasPrefix(upper, "TERMINATE TRANSACTION") {
				// Authorization is checked per resolved target below, because a
				// transaction may belong to another database/user than this session.
				requirements = nil
			}
			if showSettingsRE.MatchString(adminQuery) {
				// Setting globs are enforced on each SHOW SETTINGS result row so
				// partial grants and DENY exceptions redact only matching names.
				// Still require at least one positive SHOW SETTING grant.
				grantRequirement := privilegeRequirement{Scope: "DBMS", Action: "SHOW SETTING"}
				granted, _ := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", grantRequirement)
				if !granted {
					return fmt.Errorf("administrative query requires privilege SHOW SETTING on DBMS")
				}
				requirements = nil
			}
			if strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
				needsNameManagement := true // fail closed if the selected database is unavailable
				needsDropConstraint := true // fail closed if the current graph type cannot be inspected
				if selected, err := s.selectedDB(cs); err == nil {
					if required, tokenErr := selected.GraphTypeRequiresNameManagement(adminQuery, params); tokenErr == nil {
						needsNameManagement = required
					}
					if required, privilegeErr := selected.GraphTypeRequiresDropConstraint(adminQuery, params); privilegeErr == nil {
						needsDropConstraint = required
					}
				}
				requirements = graphTypeAdminPrivilegeRequirements(adminQuery, needsNameManagement, needsDropConstraint)
			}
			if match := alterDefaultLanguageRE.FindStringSubmatch(adminQuery); match != nil && s.manager != nil && s.manager.IsCompositeDatabase(match[1]) {
				requirements = []privilegeRequirement{{Scope: "DATABASE", Action: "ALTER COMPOSITE DATABASE", Element: match[1]}}
			}
			if match := alterDatabaseOptionRE.FindStringSubmatch(adminQuery); match != nil && match[2] != "" && s.manager != nil && !s.manager.HasDatabase(unquoteAdminIdentifier(match[1])) {
				requirements = nil
			}
			if match := removeDatabaseOptionRE.FindStringSubmatch(adminQuery); match != nil && match[2] != "" && s.manager != nil && !s.manager.HasDatabase(unquoteAdminIdentifier(match[1])) {
				requirements = nil
			}
			restrictLocalAliasManagementInheritance(requirements, adminQuery, s.manager)
			for _, req := range requirements {
				database := strings.TrimSpace(cs.database)
				if req.Element != "" && req.Element != "*" {
					database = req.Element
				}
				if database == "" {
					database = "gql"
				}
				granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, req)
				if req.Scope == "DATABASE" && databaseManagementPrivilegeCanBeDBMSScoped(req.Action) {
					dbmsRequirement := req
					dbmsRequirement.Scope = "DBMS"
					globalGranted, globalDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", dbmsRequirement)
					granted = granted || globalGranted
					denied = denied || globalDenied
				}
				if denied || !granted {
					return fmt.Errorf("administrative query requires privilege %s on %s", req.Action, req.Scope)
				}
			}
			// SHOW table pipelines parse WHERE/YIELD expressions after the
			// administration command has been authorized. Inspect user-defined
			// function calls here as well: the full SHOW statement is dispatched
			// by the admin adapter and is not parsed by the ordinary query path.
			if err := s.authorizeUserFunctionCalls(cs, adminQuery, params); err != nil {
				return err
			}
			if showSettingsRE.MatchString(adminQuery) {
				if err := s.authorizeShowSettingsProcedureCalls(cs, adminQuery); err != nil {
					return err
				}
			}
			// SHOW CURRENT GRAPH TYPE is dispatched as an administrative source,
			// but a YIELD continuation can contain ordinary graph reads/writes.
			// Parse that suffix below so graph privilege checks (especially DENY)
			// apply to it as they do to a standalone Cypher query.
			adminPrivilegeAuthorized = true
			if tail := graphTypeAuthorizationTailOffset(adminQuery); tail >= 0 {
				query = strings.TrimSpace(adminQuery[tail:])
				adminPrivilegeAuthorized = false
			} else if tail := showAdminAuthorizationTailOffset(adminQuery); tail >= 0 {
				query = strings.TrimSpace(adminQuery[tail:])
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else if showFunctionsRE.MatchString(adminQuery) || showProceduresRE.MatchString(adminQuery) {
			// Listing the function/procedure catalog is available to any user with access
			// to the selected database; it is not an admin-only command in Neo4j.
			// Keep database ACCESS enforcement even though the SHOW source itself
			// is dispatched by the administrative query adapter.
			database := strings.TrimSpace(cs.database)
			if database == "" {
				database = "gql"
			}
			if s.manager != nil {
				database = s.manager.CanonicalName(database)
			}
			granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
				privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
			if denied || !granted {
				return s.databaseAccessDenied(cs, database)
			}
			adminPrivilegeAuthorized = true
			if tail := showAdminAuthorizationTailOffset(adminQuery); tail >= 0 {
				query = strings.TrimSpace(adminQuery[tail:])
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else if showFunctionsExecutableRE.MatchString(adminQuery) || showProceduresExecutableRE.MatchString(adminQuery) {
			// Current-user executable catalog views are self-service commands,
			// but still flow through the continuation checks below.
			adminPrivilegeAuthorized = true
			if tail := showAdminAuthorizationTailOffset(adminQuery); tail >= 0 {
				query = strings.TrimSpace(adminQuery[tail:])
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else {
			if !hasRole(cs, "admin") {
				return fmt.Errorf("administrative query requires admin role")
			}
			adminPrivilegeAuthorized = true
		}
	}
	if showFunctionsExecutableRE.MatchString(query) || showProceduresExecutableRE.MatchString(query) {
		// These commands are dispatched to their catalogs after administrative
		// authorization; they are not graph-reading Cypher queries.
		return nil
	}
	if privilegeRE.MatchString(query) || privilegePatternRE.MatchString(query) || privilegeRelationshipPatternRE.MatchString(query) || privilegePathRE.MatchString(query) || privilegeHomeRE.MatchString(query) || privilegeLoadRE.MatchString(query) {
		requirement := privilegeRequirement{Scope: "DBMS", Action: "ASSIGN PRIVILEGE"}
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "REVOKE") {
			requirement.Action = "REMOVE PRIVILEGE"
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", requirement)
		if denied || !granted {
			return fmt.Errorf("privilege administration requires an applicable DBMS privilege")
		}
	}
	if privilegeDBMSRE.MatchString(query) || privilegeLoadRE.MatchString(query) {
		requirement := privilegeRequirement{Scope: "DBMS", Action: "ASSIGN PRIVILEGE"}
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "REVOKE") {
			requirement.Action = "REMOVE PRIVILEGE"
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", requirement)
		if denied || !granted {
			return fmt.Errorf("privilege administration requires an applicable DBMS privilege")
		}
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil // preserve the parser's normal Bolt error classification
	}
	if !adminPrivilegeAuthorized && !(showAdminContinuation && len(queryPrivilegeRequirements(parsed, query, params)) == 0) {
		database := strings.TrimSpace(cs.database)
		if database == "" {
			database = "gql"
		}
		if useDatabase, selected, useErr := cypher.ResolveUseDatabase(parsed, params); useErr != nil {
			return useErr
		} else if selected {
			database = useDatabase
		}
		requestedDatabase := database
		if s.manager != nil {
			database = s.manager.CanonicalName(database)
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
			privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
		if denied || !granted {
			return s.databaseAccessDenied(cs, requestedDatabase)
		}
	}
	if err := s.authorizeProcedureCalls(cs, parsed, params); err != nil {
		return err
	}
	if err := s.authorizeUserFunctionCalls(cs, userFunctionSource, params); err != nil {
		return err
	}
	params[cypher.LoadCSVAuthorizerParam] = cypher.LoadCSVAuthorizer(func(source string) (cypher.LoadCSVAccess, error) {
		return s.authorizeLoadCSVSource(cs, source)
	})
	decision, explicit := s.privilegeDecision(cs, parsed, query, params)
	if !decision {
		return fmt.Errorf("privilege denied for query")
	}
	if params != nil {
		delete(params, cypher.EntityAccessFilterParam)
		delete(params, cypher.EntityPropertyAccessFilterParam)
		delete(params, cypher.WriteAccessFilterParam)
		graphName := strings.TrimSpace(cs.database)
		if graphName == "" {
			graphName = "gql"
		}
		if useName, selected, err := cypher.ResolveUseDatabase(parsed, params); err == nil && selected {
			graphName = useName
		}
		if s.manager != nil {
			graphName = s.manager.CanonicalName(graphName)
		}
		filter, err := s.entityAccessFilter(cs, graphName, params)
		if err != nil {
			return err
		}
		if filter != nil {
			params[cypher.EntityAccessFilterParam] = filter
		}
		propertyFilter, err := s.entityPropertyAccessFilter(cs, graphName, params)
		if err != nil {
			return err
		}
		if propertyFilter != nil {
			params[cypher.EntityPropertyAccessFilterParam] = propertyFilter
		}
		if filter := s.writeAccessFilter(cs, graphName); filter != nil {
			params[cypher.WriteAccessFilterParam] = filter
		}
		params[cypher.DatabaseNameVisibilityParam] = cypher.DatabaseNameVisibility(func(database string) bool {
			return s.databaseNameVisibleTo(cs, database)
		})
	}
	if queryHasWriteOutsideRoutedSubqueries(parsed) {
		if !hasRole(cs, "writer") && !explicit && !isStandaloneServerManagementCall(parsed) {
			return fmt.Errorf("write query requires writer role")
		}
	} else if len(queryPrivilegeRequirements(parsed, query, params)) > 0 && !hasReadRole(cs) && !explicit && !adminPrivilegeAuthorized {
		graphName := strings.TrimSpace(cs.database)
		if graphName == "" {
			graphName = "gql"
		}
		if useName, selected, useErr := cypher.ResolveUseDatabase(parsed, params); useErr == nil && selected {
			graphName = useName
		}
		if s.manager != nil {
			graphName = s.manager.CanonicalName(graphName)
		}
		if !s.hasGraphReadGrant(cs, graphName, queryPrivilegeRequirements(parsed, query, params)) {
			return fmt.Errorf("read query requires reader role")
		}
	}
	if cypher.HasWrite(parsed) && hasRole(cs, "editor") && !hasRole(cs, "publisher") {
		if err := s.authorizeEditorTokens(cs, parsed, query, params); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) authorizeSchemaChange(cs *connState, database, action string) error {
	requirement := privilegeRequirement{Scope: "DATABASE", Action: action, Element: "*"}
	granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, requirement)
	if denied || !granted {
		return fmt.Errorf("administrative query requires privilege %s on %s", action, requirement.Scope)
	}
	return nil
}

func (s *Server) withRoutedDatabaseAuthorization(cs *connState, params cypher.Params) cypher.Params {
	if params == nil {
		params = cypher.Params{}
	}
	if !s.authEnabled() {
		return params
	}
	copyParams := make(cypher.Params, len(params)+1)
	for key, value := range params {
		copyParams[key] = value
	}
	copyParams[cypher.RoutedDatabaseAuthorizerParam] = cypher.RoutedDatabaseAuthorizer(func(database string, query *cypher.Query, source string, routedParams cypher.Params) (cypher.Params, error) {
		requestedDatabase := database
		if s.manager != nil {
			database = s.manager.CanonicalName(database)
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
			privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
		if denied || !granted {
			return nil, s.databaseAccessDenied(cs, requestedDatabase)
		}
		requirements := queryPrivilegeRequirements(query, source, routedParams)
		if refined, ok := s.resolveDynamicWritePrivilegeRequirements(cs, query, source, routedParams, requirements); ok {
			requirements = refined
		}
		requirements = append(requirements, s.newSchemaTokenPrivilegeRequirements(cs, query, routedParams, database, requirements)...)
		for _, requirement := range requirements {
			granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, requirement)
			if denied {
				return nil, fmt.Errorf("privilege denied for routed query")
			}
			if !granted {
				if query != nil && cypher.HasWrite(query) {
					if !hasRole(cs, "writer") && !hasRole(cs, "editor") && !hasRole(cs, "publisher") {
						return nil, fmt.Errorf("write query requires writer role")
					}
				} else if !hasReadRole(cs) {
					return nil, fmt.Errorf("read query requires reader role")
				}
			}
		}
		if routedParams == nil {
			routedParams = cypher.Params{}
		}
		authorizedParams := make(cypher.Params, len(routedParams)+2)
		for key, value := range routedParams {
			authorizedParams[key] = value
		}
		delete(authorizedParams, cypher.EntityAccessFilterParam)
		delete(authorizedParams, cypher.EntityPropertyAccessFilterParam)
		delete(authorizedParams, cypher.WriteAccessFilterParam)
		// Explicit graph grants can be entity- or property-scoped. Rebuild the
		// runtime filters against the routed target instead of reusing filters
		// derived for the session database.
		filter, err := s.entityAccessFilter(cs, database, authorizedParams)
		if err != nil {
			return nil, err
		}
		if filter != nil {
			authorizedParams[cypher.EntityAccessFilterParam] = filter
		}
		propertyFilter, err := s.entityPropertyAccessFilter(cs, database, authorizedParams)
		if err != nil {
			return nil, err
		}
		if propertyFilter != nil {
			authorizedParams[cypher.EntityPropertyAccessFilterParam] = propertyFilter
		}
		if filter := s.writeAccessFilter(cs, database); filter != nil {
			authorizedParams[cypher.WriteAccessFilterParam] = filter
		}
		return authorizedParams, nil
	})
	return copyParams
}

func queryHasWriteOutsideRoutedSubqueries(query *cypher.Query) bool {
	if query == nil {
		return false
	}
	var clausesHaveWrite func([]cypher.Clause) bool
	clausesHaveWrite = func(clauses []cypher.Clause) bool {
		for _, clause := range clauses {
			switch value := clause.(type) {
			case cypher.CreateClause, cypher.MergeClause, cypher.SetClause, cypher.RemoveClause, cypher.DeleteClause:
				return true
			case cypher.CallClause:
				if cypher.ProcedureWritesGraph(value.Proc) {
					return true
				}
			case cypher.ForeachClause:
				if clausesHaveWrite(value.Updates) {
					return true
				}
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					if clausesHaveWrite([]cypher.Clause{part}) {
						return true
					}
				}
			case cypher.SubqueryClause:
				if len(value.Clauses) > 0 {
					if _, routed := value.Clauses[0].(cypher.UseClause); routed {
						continue // The routed authorization callback checks its writes.
					}
				}
				if clausesHaveWrite(value.Clauses) {
					return true
				}
			case cypher.ConditionalClause:
				for _, branch := range value.Branches {
					if queryHasWriteOutsideRoutedSubqueries(branch.Query) {
						return true
					}
				}
				if queryHasWriteOutsideRoutedSubqueries(value.Else) {
					return true
				}
			}
		}
		return false
	}
	if clausesHaveWrite(query.Clauses) {
		return true
	}
	return queryHasWriteOutsideRoutedSubqueries(query.UnionLeft) ||
		queryHasWriteOutsideRoutedSubqueries(query.Union) ||
		queryHasWriteOutsideRoutedSubqueries(query.NextQuery)
}

func queryHasMergeClause(query *cypher.Query) bool {
	if query == nil {
		return false
	}
	var clausesHaveMerge func([]cypher.Clause) bool
	clausesHaveMerge = func(clauses []cypher.Clause) bool {
		for _, clause := range clauses {
			switch value := clause.(type) {
			case cypher.MergeClause:
				return true
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					if clausesHaveMerge([]cypher.Clause{part}) {
						return true
					}
				}
			case cypher.SubqueryClause:
				if clausesHaveMerge(value.Clauses) {
					return true
				}
			case cypher.ForeachClause:
				if clausesHaveMerge(value.Updates) {
					return true
				}
			case cypher.ConditionalClause:
				for _, branch := range value.Branches {
					if queryHasMergeClause(branch.Query) {
						return true
					}
				}
				if queryHasMergeClause(value.Else) {
					return true
				}
			}
		}
		return false
	}
	return clausesHaveMerge(query.Clauses) || queryHasMergeClause(query.UnionLeft) ||
		queryHasMergeClause(query.Union) || queryHasMergeClause(query.NextQuery)
}

func graphTypeAuthorizationTailOffset(query string) int {
	upper := strings.ToUpper(query)
	if !strings.HasPrefix(strings.TrimSpace(upper), "SHOW CURRENT GRAPH TYPE") {
		return -1
	}
	return authorizationTailOffsetAfterYield(query)
}

func showAdminAuthorizationTailOffset(query string) int {
	upper := strings.ToUpper(strings.TrimSpace(query))
	if !strings.HasPrefix(upper, "SHOW ") || !strings.Contains(upper, " YIELD ") {
		return -1
	}
	return authorizationTailOffsetAfterYield(query)
}

func validateShowCurrentUserPipeline(query string) error {
	if !showCurrentUserPipeRE.MatchString(query) {
		return nil
	}
	tail := authorizationTailOffsetAfterYield(query)
	if tail < 0 {
		return nil
	}
	suffix := strings.TrimSpace(query[tail:])
	upper := strings.ToUpper(suffix)
	if strings.HasPrefix(upper, "WHERE ") || strings.HasPrefix(upper, "RETURN ") {
		return nil
	}
	clause := strings.Fields(upper)
	return fmt.Errorf("cypher: unexpected clause %s after SHOW CURRENT USER YIELD", clause[0])
}

func authorizationTailOffsetAfterYield(query string) int {
	upper := strings.ToUpper(query)
	yield := strings.Index(upper, " YIELD ")
	if yield < 0 {
		return -1
	}
	keywords := []string{"OPTIONAL MATCH", "OPTIONAL CALL", "DETACH DELETE", "LOAD CSV", "WITH", "UNWIND", "MATCH", "CALL", "CREATE", "INSERT", "MERGE", "SET", "REMOVE", "DELETE", "LET", "FOR", "FILTER", "NEXT", "FINISH", "USE", "SEARCH", "UNION", "RETURN"}
	var quote byte
	depth := 0
	for i := yield + len(" YIELD "); i < len(query); i++ {
		ch := query[i]
		if quote != 0 {
			if ch == quote {
				if i+1 < len(query) && query[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote = ch
			continue
		}
		switch ch {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 || (i > 0 && !strings.ContainsRune(" \t\r\n", rune(query[i-1]))) {
			continue
		}
		for _, keyword := range keywords {
			if !strings.HasPrefix(upper[i:], keyword) {
				continue
			}
			end := i + len(keyword)
			if end < len(query) && !strings.ContainsRune(" \t\r\n;", rune(query[end])) {
				continue
			}
			return i
		}
	}
	return -1
}

func (s *Server) authorizeShowSettingsProcedureCalls(cs *connState, query string) error {
	callAt := showSettingsCallOffset(query, 0)
	if callAt < 0 {
		return nil
	}
	parsed, err := cypher.Parse(strings.TrimSpace(query[callAt:]))
	if err != nil {
		return err
	}
	return s.authorizeProcedureCalls(cs, parsed)
}

func showSettingsCallOffset(query string, start int) int {
	var quote byte
	depth := 0
	for index := start; index+4 <= len(query); index++ {
		char := query[index]
		if quote != 0 {
			if char == quote {
				if index+1 < len(query) && query[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch char {
		case '\'', '"', '`':
			quote = char
			continue
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 || !strings.EqualFold(query[index:index+4], "CALL") {
			continue
		}
		beforeOK := index == 0 || strings.ContainsRune(" \t\r\n", rune(query[index-1]))
		after := index + 4
		afterOK := after == len(query) || strings.ContainsRune(" \t\r\n", rune(query[after]))
		if beforeOK && afterOK {
			return index
		}
	}
	return -1
}

func (s *Server) authorizeLoadCSVSource(cs *connState, source string) (cypher.LoadCSVAccess, error) {
	if cs == nil {
		return cypher.LoadCSVAccess{}, nil
	}
	s.usersMu.RLock()
	var privileges []Privilege
	for _, role := range cs.roles {
		for _, privilege := range s.rolePrivileges[strings.ToLower(role)] {
			if privilege.Scope == "FILE" && privilege.Action == "LOAD" {
				privileges = append(privileges, privilege)
			}
		}
	}
	publicPrivileges, publicConfigured := s.rolePrivileges["public"]
	if !publicConfigured {
		publicPrivileges = defaultPublicPrivileges()
	}
	for _, privilege := range publicPrivileges {
		if privilege.Scope == "FILE" && privilege.Action == "LOAD" {
			privileges = append(privileges, privilege)
		}
	}
	s.usersMu.RUnlock()

	allDataGranted, allDataDenied := false, false
	var cidrPrivileges []Privilege
	for _, privilege := range privileges {
		selector := strings.ToUpper(strings.TrimSpace(privilege.Graph))
		if selector == "ALL DATA" {
			if privilege.Effect == "DENY" {
				allDataDenied = true
			} else if privilege.Effect == "GRANT" {
				allDataGranted = true
			}
		} else if strings.HasPrefix(selector, "CIDR ") {
			cidrPrivileges = append(cidrPrivileges, privilege)
		}
	}
	if allDataDenied {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV source is denied by LOAD ON ALL DATA")
	}
	if allDataGranted && len(cidrPrivileges) == 0 {
		return cypher.LoadCSVAccess{}, nil
	}
	needCIDRMatch := !allDataGranted
	for _, privilege := range cidrPrivileges {
		if privilege.Effect == "DENY" {
			needCIDRMatch = true
			break
		}
	}

	var addresses []net.IP
	parsed, parseErr := url.Parse(source)
	if parseErr == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "ftp")) && parsed.Hostname() != "" {
		if ip := net.ParseIP(parsed.Hostname()); ip != nil {
			addresses = []net.IP{ip}
		} else if needCIDRMatch {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			resolved, err := net.DefaultResolver.LookupIPAddr(ctx, parsed.Hostname())
			cancel()
			if err != nil {
				return cypher.LoadCSVAccess{}, fmt.Errorf("cannot resolve LOAD CSV host for CIDR authorization: %w", err)
			}
			for _, address := range resolved {
				addresses = append(addresses, address.IP)
			}
		}
	}

	granted, denied := allDataGranted, false
	var pinnedIP string
	for _, privilege := range cidrPrivileges {
		selector := strings.TrimSpace(privilege.Graph)
		_, rawCIDR, ok := strings.Cut(selector, " ")
		if !ok {
			continue
		}
		_, network, err := net.ParseCIDR(strings.TrimSpace(rawCIDR))
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if !network.Contains(address) {
				continue
			}
			if privilege.Effect == "DENY" {
				denied = true
			} else if privilege.Effect == "GRANT" {
				granted = true
				if pinnedIP == "" {
					pinnedIP = address.String()
				}
			}
		}
	}
	if denied || !granted {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV requires an applicable LOAD privilege for source %q", source)
	}
	if allDataGranted {
		return cypher.LoadCSVAccess{}, nil
	}
	if pinnedIP == "" {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV source %q is outside granted CIDR ranges", source)
	}
	return cypher.LoadCSVAccess{ResolvedIP: pinnedIP}, nil
}

func (s *Server) databaseNameVisibleTo(cs *connState, database string) bool {
	if cs == nil || strings.TrimSpace(database) == "" {
		return false
	}
	if s.manager != nil {
		database = s.manager.CanonicalName(database)
	}
	granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
		privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
	accessVisible := granted && !denied
	dbmsVisible := false
	managementActions := []string{"DATABASE MANAGEMENT"}
	if s.manager != nil && s.manager.IsCompositeDatabase(database) {
		managementActions = append(managementActions,
			"CREATE COMPOSITE DATABASE", "DROP COMPOSITE DATABASE", "ALTER COMPOSITE DATABASE", "COMPOSITE DATABASE MANAGEMENT")
	} else {
		managementActions = append(managementActions,
			"CREATE DATABASE", "DROP DATABASE", "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE")
	}
	for _, action := range managementActions {
		granted, denied = s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "",
			privilegeRequirement{Scope: "DBMS", Action: action})
		dbmsVisible = dbmsVisible || granted && !denied
	}
	// Database-management privileges intentionally expose database metadata
	// regardless of ACCESS grants or denies. They do not grant ACCESS itself;
	// query authorization and graph access continue to enforce that separately.
	return accessVisible || dbmsVisible
}

func (s *Server) databaseAccessDenied(cs *connState, database string) error {
	exists := strings.EqualFold(strings.TrimSpace(database), "gql") && s.db != nil
	if s.manager != nil {
		exists = s.manager.HasDatabase(database) || s.manager.IsRemoteAlias(database)
	}
	if !exists {
		return fmt.Errorf("database %q does not exist or access is denied", database)
	}
	roles := []string{"PUBLIC"}
	if cs != nil {
		for _, role := range cs.roles {
			if !strings.EqualFold(role, "PUBLIC") {
				roles = append(roles, role)
			}
		}
		sort.Slice(roles[1:], func(i, j int) bool {
			return strings.ToLower(roles[i+1]) < strings.ToLower(roles[j+1])
		})
		return fmt.Errorf("ACCESS on database '%s' is not allowed for user '%s' with roles [%s].", database, cs.principal, strings.Join(roles, ", "))
	}
	return fmt.Errorf("ACCESS on database '%s' is not allowed for user with roles [%s].", database, strings.Join(roles, ", "))
}

func isStandaloneServerManagementCall(query *cypher.Query) bool {
	if query == nil || query.Union != nil || len(query.Clauses) < 1 || len(query.Clauses) > 2 {
		return false
	}
	call, ok := query.Clauses[0].(cypher.CallClause)
	if !ok || !(isServerManagementProcedure(call.Proc) || strings.EqualFold(strings.TrimSpace(call.Proc), "dbms.setDefaultDatabase")) {
		return false
	}
	if len(query.Clauses) == 2 {
		_, ok = query.Clauses[1].(cypher.ReturnClause)
	}
	return ok
}

func isServerManagementProcedure(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "dbms.cluster.cordonserver", "dbms.cluster.uncordonserver", "dbms.cluster.setautomaticallyenablefreeservers", "dbms.cluster.reallocatedatabase", "dbms.cluster.reallocatenumberofdatabases", "dbms.cluster.deallocatedatabasefromserver", "dbms.cluster.deallocatedatabasefromservers", "dbms.cluster.deallocatenumberofdatabases", "dbms.setdefaultallocationnumbers", "dbms.showtopologygraphconfig":
		return true
	default:
		return false
	}
}

func (s *Server) authorizeUserFunctionCalls(cs *connState, query string, queryParams ...cypher.Params) error {
	if cs == nil {
		return nil
	}
	functions, err := cypher.UserDefinedFunctionsCalled(query)
	if err != nil {
		return err
	}
	functionByName := make(map[string]cypher.FunctionInfo, len(functions))
	boosts := make(map[string]bool, len(functions))
	for _, function := range functions {
		functionByName[strings.ToLower(function.Name)] = function
	}
	if len(queryParams) > 0 && queryParams[0] != nil {
		queryParams[0][cypher.UserFunctionBoostsParam] = boosts
		queryParams[0][cypher.UserFunctionAuthorizerParam] = cypher.UserFunctionAuthorizer(func(name string) (bool, error) {
			function, ok := functionByName[strings.ToLower(name)]
			if !ok {
				return false, fmt.Errorf("user-defined function %s is not registered for authorization", name)
			}
			if len(function.RolesExecution) > 0 && !functionRolesAllow(function.RolesExecution, cs.roles) {
				return false, fmt.Errorf("function %s is not executable by the current user roles", function.Name)
			}
			granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{
				Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION " + strings.ToLower(function.Name),
			})
			if denied || !granted {
				return false, fmt.Errorf("user-defined function requires privilege EXECUTE USER DEFINED FUNCTION %s", function.Name)
			}
			boostedGranted, boostedDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{
				Scope: "DBMS", Action: "EXECUTE BOOSTED USER DEFINED FUNCTION " + strings.ToLower(function.Name),
			})
			boostedRoleAllowed := len(function.RolesBoostedExecution) == 0 || functionRolesAllow(function.RolesBoostedExecution, cs.roles)
			return boostedGranted && !boostedDenied && boostedRoleAllowed, nil
		})
	}
	return nil
}

// authorizeProcedureCalls checks every procedure invocation in a query, including
// calls inside subqueries and FOREACH bodies. Looking only at a query prefix lets
// `MATCH ... CALL dbms.*` bypass the same checks applied to a standalone CALL.
func (s *Server) authorizeProcedureCalls(cs *connState, query *cypher.Query, queryParams ...cypher.Params) error {
	if cs == nil || query == nil {
		return nil
	}
	var params cypher.Params
	if len(queryParams) > 0 {
		params = queryParams[0]
	}
	var boosts map[string]bool
	if len(queryParams) > 0 && queryParams[0] != nil {
		boosts = make(map[string]bool)
		queryParams[0][cypher.ProcedureBoostsParam] = boosts
	}
	var calls func(*cypher.Query) error
	var clauses func([]cypher.Clause) error
	clauses = func(items []cypher.Clause) error {
		for _, clause := range items {
			switch value := clause.(type) {
			case cypher.CallClause:
				procedureName := strings.TrimSpace(value.Proc)
				privilegeName := strings.ToLower(procedureName)
				executionRoles, boostedRoles, registered := cypher.ProcedureExecutionRoles(procedureName)
				if registered && len(executionRoles) > 0 && !functionRolesAllow(executionRoles, cs.roles) {
					return fmt.Errorf("procedure %s is not executable by the current user roles", procedureName)
				}
				switch strings.ToLower(procedureName) {
				case "dbms.recreatedatabase":
					for _, action := range []string{"CREATE DATABASE", "DROP DATABASE"} {
						granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{
							Scope: "DBMS", Action: action, Element: "*",
						})
						if denied || !granted {
							return fmt.Errorf("dbms.recreateDatabase requires privileges CREATE DATABASE and DROP DATABASE on DBMS")
						}
					}
					continue
				case "dbms.listtransactions":
					// The callback filters each row by transaction owner and always
					// includes the caller's own transactions.
					continue
				case "dbms.killtransaction", "dbms.killtransactions", "dbms.killquery", "dbms.killqueries":
					// The callback resolves each target before applying the same
					// owner-aware policy as TERMINATE TRANSACTIONS.
					continue
				}
				if cypher.ProcedureWritesSecrets(procedureName) {
					granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "WRITE SECRETS"})
					if denied || !granted {
						return fmt.Errorf("%s requires privilege WRITE SECRETS", procedureName)
					}
				}
				if isServerManagementProcedure(procedureName) {
					granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SERVER MANAGEMENT"})
					if denied || !granted {
						return fmt.Errorf("%s requires privilege SERVER MANAGEMENT", procedureName)
					}
				} else if cypher.ProcedureIsAdmin(procedureName) {
					adminGranted, adminDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"})
					procedureGranted, procedureDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE " + privilegeName})
					boostedGranted, boostedDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + privilegeName})
					boostedRoleAllowed := len(boostedRoles) == 0 || functionRolesAllow(boostedRoles, cs.roles)
					if adminDenied || procedureDenied || boostedDenied || !boostedRoleAllowed || !(adminGranted || procedureGranted && boostedGranted) {
						return fmt.Errorf("administrative procedure requires privilege EXECUTE ADMIN PROCEDURES or matching execute and boosted procedure privileges")
					}
					if boosts != nil {
						boosts[privilegeName] = true
					}
				} else {
					granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE " + privilegeName})
					if denied || !granted {
						return fmt.Errorf("procedure %s requires privilege EXECUTE PROCEDURE %s", procedureName, procedureName)
					}
					boostedGranted, boostedDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + privilegeName})
					boostedRoleAllowed := len(boostedRoles) == 0 || functionRolesAllow(boostedRoles, cs.roles)
					if boosts != nil {
						boosts[privilegeName] = boostedGranted && !boostedDenied && boostedRoleAllowed
					}
				}
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					if err := clauses([]cypher.Clause{part}); err != nil {
						return err
					}
				}
			case cypher.SubqueryClause:
				if err := clauses(value.Clauses); err != nil {
					return err
				}
			case cypher.ForeachClause:
				if err := clauses(value.Updates); err != nil {
					return err
				}
			case cypher.ConditionalClause:
				for _, branch := range conditionalAuthorizationBranches(value, params) {
					if err := calls(branch); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	calls = func(q *cypher.Query) error {
		if q == nil {
			return nil
		}
		if err := clauses(q.Clauses); err != nil {
			return err
		}
		for _, branch := range []*cypher.Query{q.UnionLeft, q.Union, q.NextQuery} {
			if err := calls(branch); err != nil {
				return err
			}
		}
		return nil
	}
	return calls(query)
}

type entityAccessRule struct {
	effect            string
	kind              string
	elements          []string
	variable          string
	startVariable     string
	startLabels       []string
	endVariable       string
	endLabels         []string
	direction         string
	endpointNode      bool
	pathQuery         *cypher.Query
	pathBindings      []PrivilegePathBinding
	boundValues       map[string]any
	predicate         *cypher.Query
	patternProperties *cypher.Query
}

func compilePrivilegePath(privilege Privilege) (*cypher.Query, error) {
	if privilege.PathPattern == "" {
		return nil, nil
	}
	if len(privilege.PathBindings) == 0 {
		return nil, fmt.Errorf("stored graph privilege path has no bindings")
	}
	selector, err := parsePrivilegePathSelector(privilege.PathPattern)
	if err != nil {
		return nil, fmt.Errorf("invalid stored graph privilege path selector: %w", err)
	}
	if !samePathBindings(selector.bindings, privilege.PathBindings) {
		return nil, fmt.Errorf("stored graph privilege path bindings do not match its pattern")
	}
	return selector.query, nil
}

func privilegePathEntityBindings(g *graph.Graph, entity any, query *cypher.Query, pathBindings []PrivilegePathBinding, predicate *cypher.Query, params cypher.Params) (map[string]any, bool, error) {
	if query == nil {
		return nil, false, nil
	}
	result, err := cypher.ExecParams(g, query, params)
	if err != nil {
		return nil, false, fmt.Errorf("evaluate graph privilege path: %w", err)
	}
	for _, values := range result.RawRows {
		if len(values) < len(pathBindings) {
			continue
		}
		binding := make(map[string]any, len(pathBindings))
		matches := false
		for i, variable := range pathBindings {
			value := values[i]
			binding[variable.Name] = value
			matches = matches || privilegePathBindingContainsEntity(value, variable.Kind, entity)
		}
		if matches {
			if predicate != nil {
				checked, err := cypher.ExecParamsFromRows(g, predicate, params, []map[string]any{binding})
				if err != nil {
					return nil, false, fmt.Errorf("evaluate graph privilege path predicate: %w", err)
				}
				if len(checked.Rows) == 0 || len(checked.Rows[0]) == 0 {
					continue
				}
				allowed, _ := checked.Rows[0][0].(bool)
				if !allowed {
					continue
				}
			}
			return binding, true, nil
		}
	}
	return nil, false, nil
}

func privilegePathBindingContainsEntity(value any, kind string, entity any) bool {
	if entities, ok := value.([]any); ok {
		for _, candidate := range entities {
			if privilegePathBindingContainsEntity(candidate, kind, entity) {
				return true
			}
		}
		return false
	}
	if strings.EqualFold(kind, "NODE") {
		candidate, ok := value.(*graph.Node)
		current, targetOK := entity.(*graph.Node)
		return ok && targetOK && candidate.ID == current.ID
	}
	candidate, ok := value.(*graph.Relationship)
	current, targetOK := entity.(*graph.Relationship)
	return ok && targetOK && candidate.ID == current.ID
}

func privilegeEntityBindings(g *graph.Graph, entity any, variable, startVariable string, startLabels []string, endVariable string, endLabels []string, direction string) (map[string]any, bool) {
	bindings := map[string]any{}
	if variable != "" {
		bindings[variable] = entity
	}
	if len(startLabels) == 0 && len(endLabels) == 0 && startVariable == "" && endVariable == "" && direction == "" {
		return bindings, true
	}
	relationship, ok := entity.(*graph.Relationship)
	if !ok || g == nil {
		return nil, false
	}
	start, end := g.Node(relationship.Start), g.Node(relationship.End)
	labelsMatch := func(node *graph.Node, wanted []string) bool {
		if len(wanted) == 0 {
			return node != nil && !node.Deleted
		}
		if node == nil || node.Deleted {
			return false
		}
		for _, label := range node.Labels {
			if elementNameListCovers(wanted, label) {
				return true
			}
		}
		return false
	}
	makeBindings := func(left, right *graph.Node) map[string]any {
		result := make(map[string]any, 3)
		if variable != "" {
			result[variable] = relationship
		}
		if startVariable != "" {
			result[startVariable] = left
		}
		if endVariable != "" {
			result[endVariable] = right
		}
		return result
	}
	switch direction {
	case "<-":
		if labelsMatch(end, startLabels) && labelsMatch(start, endLabels) {
			return makeBindings(end, start), true
		}
	case "-":
		if labelsMatch(start, startLabels) && labelsMatch(end, endLabels) {
			return makeBindings(start, end), true
		}
		if labelsMatch(end, startLabels) && labelsMatch(start, endLabels) {
			return makeBindings(end, start), true
		}
	default:
		if labelsMatch(start, startLabels) && labelsMatch(end, endLabels) {
			return makeBindings(start, end), true
		}
	}
	return nil, false
}

func privilegeEndpointNodeBindings(g *graph.Graph, entity any, variable, startVariable string, startLabels []string, endVariable string, endLabels []string, direction string) (map[string]any, bool) {
	node, ok := entity.(*graph.Node)
	if !ok || node == nil || g == nil {
		return nil, false
	}
	incident := append(g.Neighbors(node.ID, graph.Outgoing, ""), g.Neighbors(node.ID, graph.Incoming, "")...)
	for _, relationship := range incident {
		if relationship == nil || relationship.Deleted {
			continue
		}
		bindings, matches := privilegeEntityBindings(g, relationship, variable, startVariable, startLabels, endVariable, endLabels, direction)
		if !matches {
			continue
		}
		start, startOK := bindings[startVariable].(*graph.Node)
		end, endOK := bindings[endVariable].(*graph.Node)
		if startOK && start.ID == node.ID || endOK && end.ID == node.ID {
			return bindings, true
		}
	}
	return nil, false
}

func (s *Server) entityPropertyAccessFilter(cs *connState, graphName string, params cypher.Params) (cypher.EntityPropertyAccessFilter, error) {
	writeTracker, _ := params[cypher.EntityPropertyWriteTrackerParam].(*cypher.EntityPropertyWriteTracker)
	s.usersMu.RLock()
	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(cs.principal)]; ok && strings.TrimSpace(user.HomeDatabase) != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
	}
	var privileges []Privilege
	for _, role := range cs.roles {
		privileges = append(privileges, s.rolePrivileges[strings.ToLower(role)]...)
	}
	s.usersMu.RUnlock()
	type rule struct {
		effect, kind, variable                string
		startVariable, endVariable, direction string
		elements, properties                  []string
		startLabels, endLabels                []string
		endpointNode                          bool
		pathQuery                             *cypher.Query
		pathBindings                          []PrivilegePathBinding
		boundValues                           map[string]any
		predicate, patternProperties          *cypher.Query
	}
	rules := make([]rule, 0)
	for _, privilege := range privileges {
		if privilege.Scope != "GRAPH" || !privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) || !privilegeActionCovers(privilege.Action, "READ") {
			continue
		}
		var pred, pattern *cypher.Query
		var err error
		if privilege.Predicate != "" {
			pred, err = cypher.Parse("RETURN (" + privilege.Predicate + ") AS __gql_allowed")
			if err != nil {
				return nil, fmt.Errorf("invalid stored privilege predicate: %w", err)
			}
		}
		if privilege.PatternProperties != "" {
			pattern, err = cypher.Parse("RETURN {" + privilege.PatternProperties + "} AS __gql_properties")
			if err != nil {
				return nil, fmt.Errorf("invalid stored privilege pattern properties: %w", err)
			}
		}
		pathQuery, err := compilePrivilegePath(privilege)
		if err != nil {
			return nil, err
		}
		compiled := rule{effect: privilege.Effect, kind: privilege.EntityKind, variable: privilege.PredicateVariable, startVariable: privilege.StartVariable, endVariable: privilege.EndVariable, direction: privilege.PatternDirection, elements: append([]string(nil), privilege.Elements...), properties: append([]string(nil), privilege.Properties...), startLabels: append([]string(nil), privilege.StartLabels...), endLabels: append([]string(nil), privilege.EndLabels...), pathQuery: pathQuery, pathBindings: append([]PrivilegePathBinding(nil), privilege.PathBindings...), predicate: pred, patternProperties: pattern}
		rules = append(rules, compiled)
		if privilege.EntityKind == "RELATIONSHIP" && (privilege.StartVariable != "" || privilege.EndVariable != "" || len(privilege.StartLabels) > 0 || len(privilege.EndLabels) > 0) {
			endpointRule := compiled
			endpointRule.kind = "NODE"
			endpointRule.elements = nil
			endpointRule.endpointNode = true
			rules = append(rules, endpointRule)
		}
	}
	queryParams := make(cypher.Params, len(params))
	for key, value := range params {
		if key != cypher.EntityAccessFilterParam && key != cypher.EntityPropertyAccessFilterParam {
			queryParams[key] = value
		}
	}
	return func(kind string, entity any, property string, g *graph.Graph) (bool, error) {
		var labels []string
		switch v := entity.(type) {
		case *graph.Node:
			labels = v.Labels
		case *graph.Relationship:
			labels = []string{v.Type}
		default:
			return true, nil
		}
		relevant := make([]rule, 0)
		for _, candidate := range rules {
			if candidate.kind != "" && candidate.kind != "ELEMENT" && !strings.EqualFold(candidate.kind, kind) {
				continue
			}
			if len(candidate.elements) > 0 {
				covers := false
				for _, label := range labels {
					if elementNameListCovers(candidate.elements, label) {
						covers = true
						break
					}
				}
				if !covers {
					continue
				}
			}
			if len(candidate.properties) > 0 {
				covers := false
				for _, name := range candidate.properties {
					if name == "*" || name == property {
						covers = true
						break
					}
				}
				if !covers {
					continue
				}
			}
			if candidate.pathQuery != nil {
				binding, matches, err := privilegePathEntityBindings(g, entity, candidate.pathQuery, candidate.pathBindings, candidate.predicate, queryParams)
				if err != nil {
					return false, err
				}
				if !matches {
					continue
				}
				candidate.boundValues = binding
			} else if candidate.endpointNode {
				binding, matchesEndpoints := privilegeEndpointNodeBindings(g, entity, candidate.variable, candidate.startVariable, candidate.startLabels, candidate.endVariable, candidate.endLabels, candidate.direction)
				if !matchesEndpoints {
					continue
				}
				candidate.boundValues = binding
			} else {
				_, matchesEndpoints := privilegeEntityBindings(g, entity, candidate.variable, candidate.startVariable, candidate.startLabels, candidate.endVariable, candidate.endLabels, candidate.direction)
				if !matchesEndpoints {
					continue
				}
			}
			relevant = append(relevant, candidate)
		}
		if len(relevant) == 0 {
			if len(rules) > 0 {
				return hasReadRole(cs) || writeTracker.WasWritten(kind, entity, property), nil
			}
			granted, denied := false, false
			for _, element := range labels {
				allow, deny := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, graphName, privilegeRequirement{
					Scope: "GRAPH", Action: "READ", EntityKind: kind, Element: element, Property: property,
				})
				granted = granted || allow
				denied = denied || deny
			}
			if denied {
				return false, nil
			}
			return granted || hasReadRole(cs) || writeTracker.WasWritten(kind, entity, property), nil
		}
		matchedGrant := false
		for _, candidate := range relevant {
			binding := candidate.boundValues
			if binding == nil {
				binding, _ = privilegeEntityBindings(g, entity, candidate.variable, candidate.startVariable, candidate.startLabels, candidate.endVariable, candidate.endLabels, candidate.direction)
			}
			if candidate.patternProperties != nil {
				result, err := cypher.ExecParamsFromRows(g, candidate.patternProperties, queryParams, []map[string]any{binding})
				if err != nil {
					return false, err
				}
				if len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
					continue
				}
				want, ok := result.Rows[0][0].(map[string]any)
				actual := entityPropertyMap(entity)
				if !ok || actual == nil {
					continue
				}
				equal := true
				for key, value := range want {
					have, exists := actual[key]
					if !exists || !reflect.DeepEqual(have, value) {
						equal = false
						break
					}
				}
				if !equal {
					continue
				}
			}
			if candidate.predicate != nil {
				if !privilegePredicateListMembershipApplies(candidate.predicate, binding) {
					continue
				}
				result, err := cypher.ExecParamsFromRows(g, candidate.predicate, queryParams, []map[string]any{binding})
				if err != nil {
					return false, err
				}
				if len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
					continue
				}
				allowed, _ := result.Rows[0][0].(bool)
				if !allowed {
					continue
				}
			}
			if candidate.effect == "DENY" {
				// Neo4j permits an entity's own property write to be returned from
				// the same query even when READ is explicitly denied. The query-local
				// tracker is updated only after the write, so earlier reads remain
				// masked by this DENY.
				if !writeTracker.WasWritten(kind, entity, property) {
					return false, nil
				}
				continue
			}
			matchedGrant = true
		}
		return hasReadRole(cs) || matchedGrant || writeTracker.WasWritten(kind, entity, property), nil
	}, nil
}

func (s *Server) entityAccessFilter(cs *connState, graphName string, params cypher.Params) (cypher.EntityAccessFilter, error) {
	s.usersMu.RLock()
	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(cs.principal)]; ok && strings.TrimSpace(user.HomeDatabase) != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
	}
	var privileges []Privilege
	for _, role := range cs.roles {
		privileges = append(privileges, s.rolePrivileges[strings.ToLower(role)]...)
	}
	s.usersMu.RUnlock()

	rules := make([]entityAccessRule, 0)
	var unconditionalTraversalGrants []Privilege
	for _, privilege := range privileges {
		if privilege.Scope == "GRAPH" && privilege.Effect == "GRANT" && !privilegeHasEntityAccessScope(privilege) && privilegeActionCovers(privilege.Action, "TRAVERSE") && privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) {
			unconditionalTraversalGrants = append(unconditionalTraversalGrants, privilege)
		}
		if privilege.Scope != "GRAPH" || !privilegeHasEntityAccessScope(privilege) || !privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) {
			continue
		}
		if !privilegeActionCovers(privilege.Action, "TRAVERSE") {
			continue
		}
		var compiledPredicate, compiledProperties *cypher.Query
		var err error
		if privilege.Predicate != "" {
			compiledPredicate, err = cypher.Parse("RETURN (" + privilege.Predicate + ") AS __gql_allowed")
			if err != nil {
				return nil, fmt.Errorf("invalid stored privilege predicate: %w", err)
			}
		}
		if privilege.PatternProperties != "" {
			compiledProperties, err = cypher.Parse("RETURN {" + privilege.PatternProperties + "} AS __gql_properties")
			if err != nil {
				return nil, fmt.Errorf("invalid stored privilege pattern properties: %w", err)
			}
		}
		pathQuery, err := compilePrivilegePath(privilege)
		if err != nil {
			return nil, err
		}
		compiled := entityAccessRule{
			effect: privilege.Effect, kind: privilege.EntityKind,
			elements: append([]string(nil), privilege.Elements...),
			variable: privilege.PredicateVariable, startVariable: privilege.StartVariable,
			startLabels: append([]string(nil), privilege.StartLabels...), endVariable: privilege.EndVariable,
			endLabels: append([]string(nil), privilege.EndLabels...), direction: privilege.PatternDirection,
			pathQuery: pathQuery, pathBindings: append([]PrivilegePathBinding(nil), privilege.PathBindings...),
			predicate: compiledPredicate, patternProperties: compiledProperties,
		}
		rules = append(rules, compiled)
		if privilege.EntityKind == "RELATIONSHIP" && (privilege.StartVariable != "" || privilege.EndVariable != "" || len(privilege.StartLabels) > 0 || len(privilege.EndLabels) > 0) {
			endpointRule := compiled
			endpointRule.kind = "NODE"
			endpointRule.elements = nil
			endpointRule.endpointNode = true
			rules = append(rules, endpointRule)
		}
	}
	if len(rules) == 0 {
		return nil, nil
	}
	queryParams := make(cypher.Params, len(params))
	for key, value := range params {
		if key != cypher.EntityAccessFilterParam && key != cypher.EntityPropertyAccessFilterParam {
			queryParams[key] = value
		}
	}
	return func(kind string, entity any, g *graph.Graph) (bool, error) {
		var labels []string
		switch value := entity.(type) {
		case *graph.Node:
			labels = value.Labels
		case *graph.Relationship:
			labels = []string{value.Type}
		default:
			return true, nil
		}
		matchedRules := make([]entityAccessRule, 0, len(rules))
		for _, rule := range rules {
			if rule.kind != "" && rule.kind != "ELEMENT" && !strings.EqualFold(rule.kind, kind) {
				continue
			}
			if len(rule.elements) > 0 {
				covers := false
				for _, label := range labels {
					if elementNameListCovers(rule.elements, label) {
						covers = true
						break
					}
				}
				if !covers {
					continue
				}
			}
			if rule.pathQuery != nil {
				binding, matches, err := privilegePathEntityBindings(g, entity, rule.pathQuery, rule.pathBindings, rule.predicate, queryParams)
				if err != nil {
					return false, err
				}
				if !matches {
					continue
				}
				rule.boundValues = binding
			} else if rule.endpointNode {
				binding, matches := privilegeEndpointNodeBindings(g, entity, rule.variable, rule.startVariable, rule.startLabels, rule.endVariable, rule.endLabels, rule.direction)
				if !matches {
					continue
				}
				rule.boundValues = binding
			} else if _, matches := privilegeEntityBindings(g, entity, rule.variable, rule.startVariable, rule.startLabels, rule.endVariable, rule.endLabels, rule.direction); !matches {
				continue
			}
			matchedRules = append(matchedRules, rule)
		}
		if len(matchedRules) == 0 {
			unconditionallyGranted := false
			for range unconditionalTraversalGrants {
				unconditionallyGranted = true
				break
			}
			return hasReadRole(cs) || unconditionallyGranted, nil
		}
		grantRules, grantMatched := hasReadRole(cs), hasReadRole(cs)
		for _, rule := range matchedRules {
			if rule.effect == "GRANT" {
				grantRules = true
			}
			bindings := rule.boundValues
			if bindings == nil {
				bindings, _ = privilegeEntityBindings(g, entity, rule.variable, rule.startVariable, rule.startLabels, rule.endVariable, rule.endLabels, rule.direction)
			}
			if rule.patternProperties != nil {
				result, err := cypher.ExecParamsFromRows(g, rule.patternProperties, queryParams, []map[string]any{bindings})
				if err != nil {
					return false, fmt.Errorf("evaluate privilege pattern properties: %w", err)
				}
				if len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
					continue
				}
				expected, ok := result.Rows[0][0].(map[string]any)
				actual := entityPropertyMap(entity)
				if !ok || len(expected) == 0 || actual == nil {
					continue
				}
				matches := true
				for key, want := range expected {
					have, exists := actual[key]
					if !exists || !reflect.DeepEqual(have, want) {
						matches = false
						break
					}
				}
				if !matches {
					continue
				}
			}
			if rule.predicate != nil {
				if !privilegePredicateListMembershipApplies(rule.predicate, bindings) {
					continue
				}
				result, err := cypher.ExecParamsFromRows(g, rule.predicate, queryParams, []map[string]any{bindings})
				if err != nil {
					return false, fmt.Errorf("evaluate privilege predicate: %w", err)
				}
				if len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
					continue
				}
				matched, _ := result.Rows[0][0].(bool)
				if !matched {
					continue
				}
			}
			if rule.effect == "DENY" {
				return false, nil
			}
			grantMatched = true
		}
		if grantRules && !grantMatched {
			return false, nil
		}
		return true, nil
	}, nil
}

func privilegeHasEntityAccessScope(privilege Privilege) bool {
	return privilege.hasScopedGraphSelector() || privilege.EntityKind != "" || len(privilege.Elements) > 0 || len(privilege.Properties) > 0
}

func entityPropertyMap(entity any) map[string]any {
	switch value := entity.(type) {
	case *graph.Node:
		return value.Props
	case *graph.Relationship:
		return value.Props
	default:
		return nil
	}
}

// privilegePredicateListMembershipApplies models the documented ABAC rule
// semantics for `value IN entity.listProperty`: a missing property or a
// non-list value makes the rule not match. Ordinary Cypher still reports its
// normal type error for `IN` with a scalar right operand.
func privilegePredicateListMembershipApplies(query *cypher.Query, bindings map[string]any) bool {
	if query == nil {
		return true
	}
	valid := true
	var visitQuery func(*cypher.Query)
	var visitExpr func(cypher.Expr)
	var visitPattern func(cypher.Pattern)
	var visitLabelExpr func(*cypher.LabelExpr)
	var visitProjection func(cypher.Projection, func(cypher.Expr))
	var visitItems func([]cypher.ReturnItem, func(cypher.Expr))
	var visitExprs func([]cypher.Expr, func(cypher.Expr))
	var visitSetItems func([]cypher.SetItem, func(cypher.Expr))
	visitLabelExpr = func(label *cypher.LabelExpr) {
		if label == nil {
			return
		}
		visitExpr(label.Dynamic)
		visitLabelExpr(label.Left)
		visitLabelExpr(label.Right)
	}
	visitPattern = func(pattern cypher.Pattern) {
		visitExpr(pattern.PathSelectorCountExpr)
		visitExpr(pattern.Where)
		if pattern.Prefix != nil {
			visitPattern(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			visitPattern(pattern.Quantified.Pattern)
			visitExpr(pattern.Quantified.Where)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case cypher.NodeElem:
				visitLabelExpr(value.LabelExpr)
				visitExpr(value.Where)
				for _, expr := range value.Props {
					visitExpr(expr)
				}
				for _, expr := range value.DynamicLabels {
					visitExpr(expr)
				}
			case cypher.RelElem:
				visitExpr(value.Where)
				for _, expr := range value.Props {
					visitExpr(expr)
				}
				for _, expr := range value.DynamicTypes {
					visitExpr(expr)
				}
			}
		}
	}
	visitExpr = func(expression cypher.Expr) {
		if !valid || expression == nil {
			return
		}
		switch value := expression.(type) {
		case cypher.BinExpr:
			if strings.EqualFold(value.Op, "IN") {
				if property, ok := value.R.(cypher.PropExpr); ok {
					if variable, ok := property.Target.(cypher.VarExpr); ok {
						entity, bound := bindings[variable.Name]
						properties := entityPropertyMap(entity)
						list, exists := properties[property.Key].([]any)
						if !bound || properties == nil || !exists || list == nil {
							valid = false
						}
					}
				}
			}
			visitExpr(value.L)
			visitExpr(value.R)
		case cypher.UnExpr:
			visitExpr(value.X)
		case cypher.CallExpr:
			for _, argument := range value.Args {
				visitExpr(argument)
			}
		case cypher.PropExpr:
			visitExpr(value.Target)
		case cypher.IndexExpr:
			visitExpr(value.Target)
			visitExpr(value.Index)
		case cypher.SliceExpr:
			visitExpr(value.Target)
			visitExpr(value.From)
			visitExpr(value.To)
		case cypher.ListExpr:
			for _, item := range value.Elems {
				visitExpr(item)
			}
		case cypher.MapExpr:
			for _, item := range value.Vals {
				visitExpr(item)
			}
		case cypher.MapProjectionExpr:
			visitExpr(value.Source)
			for _, entry := range value.Entries {
				visitExpr(entry.Expr)
			}
		case cypher.ListCompExpr:
			visitExpr(value.In)
			visitExpr(value.Where)
			visitExpr(value.Result)
		case cypher.MapCompExpr:
			visitExpr(value.In)
			visitExpr(value.Where)
			visitExpr(value.Key)
			visitExpr(value.Value)
		case cypher.PatternCompExpr:
			visitPattern(value.Pattern)
			visitExpr(value.Where)
			visitExpr(value.Result)
		case cypher.CaseExpr:
			visitExpr(value.Operand)
			for _, branch := range value.Whens {
				visitExpr(branch.When)
				visitLabelExpr(branch.Labeled)
				for _, comparison := range branch.Comparisons {
					visitExpr(comparison.Value)
					for _, dynamic := range labelExprDynamicExpressions(comparison.Labeled) {
						visitExpr(dynamic)
					}
				}
				visitExpr(branch.Then)
			}
			visitExpr(value.Else)
		case cypher.ExistsExpr:
			visitExpr(value.Arg)
		case cypher.PredCallExpr:
			visitExpr(value.List)
			visitExpr(value.Where)
		case cypher.SubqueryExpr:
			visitQuery(&cypher.Query{Clauses: value.Clauses})
		case cypher.ReduceExpr:
			visitExpr(value.Init)
			visitExpr(value.List)
			visitExpr(value.Body)
		case cypher.AllReduceExpr:
			visitExpr(value.Init)
			visitExpr(value.List)
			visitExpr(value.Step)
			visitExpr(value.Predicate)
		case cypher.LabeledExpr:
			visitExpr(value.Value)
			visitLabelExpr(&value.Expr)
		case cypher.TypePredicate:
			visitExpr(value.Value)
		case cypher.PatternExpr:
			visitPattern(value.Pattern)
		}
	}
	var visitClauses func([]cypher.Clause)
	visitClauses = func(clauses []cypher.Clause) {
		for _, clause := range clauses {
			if !valid {
				return
			}
			switch value := clause.(type) {
			case cypher.MatchClause:
				visitExpr(value.Where)
				visitExpr(value.QuantifiedPruneWhere)
				if value.Search != nil {
					visitExpr(value.Search.Query)
					visitExpr(value.Search.Where)
					visitExpr(value.Search.Analyzer)
					visitExpr(value.Search.Skip)
					visitExpr(value.Search.Limit)
				}
				for _, pattern := range value.Patterns {
					visitPattern(pattern)
				}
			case cypher.ReturnClause:
				visitProjection(value.Projection, visitExpr)
			case cypher.WithClause:
				visitProjection(value.Projection, visitExpr)
			case cypher.WhereClause:
				visitExpr(value.Expr)
			case cypher.CreateClause:
				for _, pattern := range value.Patterns {
					visitPattern(pattern)
				}
			case cypher.MergeClause:
				visitPattern(value.Pattern)
				visitSetItems(value.OnMatch, visitExpr)
				visitSetItems(value.OnCreate, visitExpr)
			case cypher.SetClause:
				visitSetItems(value.Items, visitExpr)
			case cypher.RemoveClause:
				for _, item := range value.Items {
					visitExpr(item.Target)
					for _, expr := range item.DynamicLabels {
						visitExpr(expr)
					}
				}
			case cypher.DeleteClause:
				for _, expr := range value.Items {
					visitExpr(expr)
				}
			case cypher.UnwindClause:
				visitExpr(value.Expr)
			case cypher.UseClause:
				visitExpr(value.Graph)
			case cypher.LoadCSVClause:
				visitExpr(value.URL)
				visitExpr(value.FieldTerminator)
			case cypher.LetClause:
				visitItems(value.Items, visitExpr)
			case cypher.ForClause:
				visitExpr(value.List)
			case cypher.FilterClause:
				visitExpr(value.Expr)
			case cypher.ForeachClause:
				visitExpr(value.List)
				visitClauses(value.Updates)
			case cypher.CallClause:
				visitExprs(value.Args, visitExpr)
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					visitClauses([]cypher.Clause{part})
				}
			case cypher.SubqueryClause:
				visitExpr(value.BatchSize)
				visitExpr(value.Concurrency)
				visitExpr(value.RetryFor)
				visitExprs(value.DisjointBy, visitExpr)
				visitClauses(value.Clauses)
			case cypher.ConditionalClause:
				for _, branch := range value.Branches {
					visitExpr(branch.Condition)
					if branch.Query != nil {
						visitQuery(branch.Query)
					}
				}
				if value.Else != nil {
					visitQuery(value.Else)
				}
			}
		}
	}
	visitProjection = func(projection cypher.Projection, visit func(cypher.Expr)) {
		visit(projection.Where)
		for _, item := range projection.Items {
			visit(item.Expr)
		}
		for _, expr := range projection.GroupBy {
			visit(expr)
		}
		visitOrder := projection.Order
		if visitOrder != nil {
			for _, item := range visitOrder.Items {
				visit(item.Expr)
			}
		}
		visit(projection.Skip)
		visit(projection.Limit)
	}
	visitItems = func(items []cypher.ReturnItem, visit func(cypher.Expr)) {
		for _, item := range items {
			visit(item.Expr)
		}
	}
	visitExprs = func(expressions []cypher.Expr, visit func(cypher.Expr)) {
		for _, expression := range expressions {
			visit(expression)
		}
	}
	visitSetItems = func(items []cypher.SetItem, visit func(cypher.Expr)) {
		for _, item := range items {
			visit(item.Target)
			visit(item.DynamicKey)
			visit(item.Value)
			visitExprs(item.DynamicLabels, visit)
		}
	}
	visitQuery = func(query *cypher.Query) {
		if query == nil || !valid {
			return
		}
		visitClauses(query.Clauses)
		visitQuery(query.NextQuery)
		visitQuery(query.UnionLeft)
		visitQuery(query.Union)
	}
	visitQuery(query)
	return valid
}

func graphTypeAdminPrivilegeRequirements(query string, needsNameManagement, needsDropConstraint bool) []privilegeRequirement {
	action := "SET"
	if match := regexp.MustCompile(`(?is)^ALTER CURRENT GRAPH TYPE\s+(SET|ADD|ALTER|DROP)\b`).FindStringSubmatch(query); match != nil {
		action = strings.ToUpper(match[1])
	}
	makeReq := func(name string) privilegeRequirement {
		return privilegeRequirement{Scope: "DATABASE", Action: name, Element: "*"}
	}
	withNameManagement := func(requirements []privilegeRequirement) []privilegeRequirement {
		if needsNameManagement {
			return append(requirements, makeReq("NAME MANAGEMENT"))
		}
		return requirements
	}
	switch action {
	case "SET", "ALTER":
		requirements := []privilegeRequirement{makeReq("CREATE CONSTRAINT")}
		if needsDropConstraint {
			requirements = append(requirements, makeReq("DROP CONSTRAINT"))
		}
		return withNameManagement(requirements)
	case "ADD":
		return withNameManagement([]privilegeRequirement{makeReq("CREATE CONSTRAINT")})
	default:
		return []privilegeRequirement{makeReq("DROP CONSTRAINT")}
	}
}

func (s *Server) privilegeDecision(cs *connState, q *cypher.Query, query string, params cypher.Params) (bool, bool) {
	graphName := strings.TrimSpace(cs.database)
	if graphName == "" {
		graphName = "gql"
	}
	if useName, selected, err := cypher.ResolveUseDatabase(q, params); err == nil && selected {
		graphName = useName
		if s.manager != nil {
			graphName = s.manager.CanonicalName(graphName)
		}
	}
	requirements := queryPrivilegeRequirements(q, query, params)
	if refined, ok := s.resolveDynamicWritePrivilegeRequirements(cs, q, query, params, requirements); ok {
		requirements = refined
	}
	requirements = append(requirements, s.newSchemaTokenPrivilegeRequirements(cs, q, params, graphName, requirements)...)
	postWriteReadRequirements := sameQueryPostWriteReadRequirements(q, query, params)
	if len(requirements) == 0 {
		return true, false
	}
	allExplicit := true
	for _, requirement := range requirements {
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, graphName, requirement)
		if denied {
			// Neo4j's DENY READ masks the selected property to null; it does not
			// reject the whole query. entityPropertyAccessFilter applies the
			// denial at evaluation/projection time. Other DENY actions, especially
			// TRAVERSE, still reject the query or filter out matching entities.
			if deniedGraphReadIsPropertyMask(requirement) {
				continue
			}
			// An entity-scoped TRAVERSE DENY filters rows only when the user
			// otherwise has positive access for this query. Without a matching
			// grant, preserve the normal whole-query denial.
			if requirement.Scope == "GRAPH" && granted && s.hasEntityScopedTraversalDeny(cs, graphName, requirement) {
				continue
			}
			return false, true
		}
		if !granted {
			// A property explicitly written earlier in this same query is
			// observable to its writer, but an unreadable value used before the
			// write (for example as a MERGE key) remains protected.
			if _, sameQueryWriteRead := postWriteReadRequirements[requirement]; sameQueryWriteRead {
				continue
			}
			if requirement.Action == "READ" && queryHasWriteOutsideRoutedSubqueries(q) && !queryHasMergeClause(q) {
				// Explicit graph writes may be attempted through a MATCH that
				// references a property the caller cannot read. The execution-time
				// property filter masks that value, so the entity cannot match (and
				// therefore cannot be modified using the hidden value).
				continue
			}
			allExplicit = false
		}
	}
	return true, allExplicit
}

func (s *Server) hasEntityScopedTraversalDeny(cs *connState, graphName string, requirement privilegeRequirement) bool {
	if cs == nil {
		return false
	}
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(cs.principal)]; ok && strings.TrimSpace(user.HomeDatabase) != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
		graphName = s.manager.CanonicalName(graphName)
	}
	roles := append([]string(nil), cs.roles...)
	publicIncluded := false
	for _, role := range roles {
		if strings.EqualFold(role, "public") {
			publicIncluded = true
			break
		}
	}
	if !publicIncluded {
		roles = append(roles, "public")
	}
	for _, role := range roles {
		privileges, configured := s.rolePrivileges[strings.ToLower(role)]
		if strings.EqualFold(role, "public") && !configured {
			privileges = defaultPublicPrivileges()
		} else if builtinRole(role) {
			privileges = append(builtinRolePrivileges(role), privileges...)
		}
		for _, privilege := range privileges {
			if privilege.Scope == "GRAPH" && privilege.Effect == "DENY" &&
				strings.EqualFold(privilege.Action, "TRAVERSE") && privilegeHasEntityAccessScope(privilege) &&
				len(privilege.Elements) > 0 && !nameListCovers(privilege.Elements, "*") &&
				privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) && privilegeEntityCovers(privilege, requirement) {
				return true
			}
		}
	}
	return false
}

type queryEntityPropertyRef struct {
	variable string
	property string
}

// sameQueryPostWriteReadRequirements identifies property reads in later query
// stages that refer to the same variable/property written by an earlier SET or
// CREATE. It deliberately does not treat MERGE's match key, a SET RHS, or a
// different variable's property as a read-after-write.
func sameQueryPostWriteReadRequirements(query *cypher.Query, source string, params cypher.Params) map[privilegeRequirement]struct{} {
	result := make(map[privilegeRequirement]struct{})
	if query == nil || !cypher.HasWrite(query) {
		return result
	}
	var requirements []privilegeRequirement
	for _, requirement := range queryPrivilegeRequirements(query, source, params) {
		if requirement.Scope == "GRAPH" {
			requirements = append(requirements, requirement)
		}
	}
	written := make(map[string]map[string]struct{})
	addWrite := func(variable, property string) {
		if variable == "" || property == "" {
			return
		}
		if written[variable] == nil {
			written[variable] = make(map[string]struct{})
		}
		written[variable][property] = struct{}{}
	}
	writeMap := func(variable string, expression cypher.Expr) {
		if mapping, ok := expression.(cypher.MapExpr); ok {
			for _, key := range mapping.Keys {
				addWrite(variable, key)
			}
		}
	}
	collectProperties := func(expression cypher.Expr) []queryEntityPropertyRef {
		var refs []queryEntityPropertyRef
		var visit func(cypher.Expr)
		visit = func(current cypher.Expr) {
			if current == nil {
				return
			}
			switch value := current.(type) {
			case cypher.PropExpr:
				if variable, ok := value.Target.(cypher.VarExpr); ok {
					refs = append(refs, queryEntityPropertyRef{variable: variable.Name, property: value.Key})
				}
				visit(value.Target)
			case cypher.BinExpr:
				visit(value.L)
				visit(value.R)
			case cypher.UnExpr:
				visit(value.X)
			case cypher.CallExpr:
				for _, argument := range value.Args {
					visit(argument)
				}
			case cypher.IndexExpr:
				visit(value.Target)
				visit(value.Index)
			case cypher.SliceExpr:
				visit(value.Target)
				visit(value.From)
				visit(value.To)
			case cypher.ListExpr:
				for _, item := range value.Elems {
					visit(item)
				}
			case cypher.MapExpr:
				for _, item := range value.Vals {
					visit(item)
				}
			case cypher.MapProjectionExpr:
				visit(value.Source)
				for _, entry := range value.Entries {
					visit(entry.Expr)
				}
			case cypher.ListCompExpr:
				visit(value.In)
				visit(value.Where)
				visit(value.Result)
			case cypher.MapCompExpr:
				visit(value.In)
				visit(value.Where)
				visit(value.Key)
				visit(value.Value)
			case cypher.CaseExpr:
				visit(value.Operand)
				for _, branch := range value.Whens {
					visit(branch.When)
					for _, comparison := range branch.Comparisons {
						visit(comparison.Value)
						for _, dynamic := range labelExprDynamicExpressions(comparison.Labeled) {
							visit(dynamic)
						}
					}
					visit(branch.Then)
				}
				visit(value.Else)
			case cypher.PredCallExpr:
				visit(value.List)
				visit(value.Where)
			case cypher.TypePredicate:
				visit(value.Value)
			}
		}
		visit(expression)
		return refs
	}
	markEligibleReads := func(expressions ...cypher.Expr) {
		for _, expression := range expressions {
			for _, ref := range collectProperties(expression) {
				if _, wasWritten := written[ref.variable][ref.property]; !wasWritten {
					continue
				}
				for _, read := range requirements {
					if read.Action != "READ" || read.Property != ref.property {
						continue
					}
					for _, write := range requirements {
						if write.Action == "SET PROPERTY" && write.Property == ref.property &&
							write.EntityKind == read.EntityKind && write.Element == read.Element &&
							write.TargetElement == read.TargetElement {
							result[read] = struct{}{}
							break
						}
					}
				}
			}
		}
	}
	markProjection := func(projection cypher.Projection) {
		for _, item := range projection.Items {
			markEligibleReads(item.Expr)
		}
		if projection.Order != nil {
			for _, item := range projection.Order.Items {
				markEligibleReads(item.Expr)
			}
		}
		markEligibleReads(projection.Skip, projection.Limit, projection.Where)
	}
	for _, clause := range query.Clauses {
		switch value := clause.(type) {
		case cypher.SetClause:
			for _, item := range value.Items {
				if item.Kind == cypher.SetProp || item.Kind == cypher.SetAllProps || item.Kind == cypher.SetMergeProps {
					markEligibleReads(item.Value)
				}
			}
			for _, item := range value.Items {
				variable, ok := item.Target.(cypher.VarExpr)
				if !ok {
					continue
				}
				switch item.Kind {
				case cypher.SetProp:
					if item.DynamicKey == nil {
						addWrite(variable.Name, item.Key)
					}
				case cypher.SetAllProps, cypher.SetMergeProps:
					writeMap(variable.Name, item.Value)
				}
			}
		case cypher.CreateClause:
			for _, pattern := range value.Patterns {
				for _, element := range pattern.Elements {
					switch typed := element.(type) {
					case cypher.NodeElem:
						for property := range typed.Props {
							addWrite(typed.Var, property)
						}
					case cypher.RelElem:
						for property := range typed.Props {
							addWrite(typed.Var, property)
						}
					}
				}
			}
		case cypher.WithClause:
			markProjection(value.Projection)
			carried := make(map[string]map[string]struct{})
			if value.Star {
				for variable, properties := range written {
					carried[variable] = properties
				}
			}
			for _, item := range value.Items {
				source, ok := item.Expr.(cypher.VarExpr)
				if !ok {
					continue
				}
				output := item.Alias
				if output == "" {
					output = source.Name
				}
				if properties := written[source.Name]; properties != nil {
					carried[output] = properties
				}
			}
			written = carried
		case cypher.ReturnClause:
			markProjection(value.Projection)
		case cypher.WhereClause:
			markEligibleReads(value.Expr)
		case cypher.UnwindClause:
			markEligibleReads(value.Expr)
		}
	}
	return result
}

func (s *Server) newSchemaTokenPrivilegeRequirements(cs *connState, q *cypher.Query, params cypher.Params, database string, graphRequirements []privilegeRequirement) []privilegeRequirement {
	if q == nil || !cypher.HasWrite(q) {
		return nil
	}
	tokens := cypher.WriteTokens(q)
	propertyNames := append([]string(nil), tokens.Properties...)
	for _, requirement := range graphRequirements {
		if requirement.Scope == "GRAPH" && requirement.Action == "SET PROPERTY" && requirement.Property != "" && requirement.Property != "*" {
			propertyNames = append(propertyNames, requirement.Property)
		}
	}
	if len(tokens.Labels)+len(tokens.Types)+len(propertyNames) == 0 && !tokens.DynamicPropertyKey {
		return nil
	}
	if s.manager != nil && s.manager.IsRemoteAlias(database) {
		return nil // the remote DBMS performs its own schema-token authorization
	}
	var selected *db.DB
	var err error
	if s.manager != nil {
		selected, err = s.manager.Get(database)
	} else {
		selected, err = s.selectedDB(cs)
	}
	if err != nil || selected == nil {
		return nil
	}
	knownLabels, knownTypes, knownProperties := selected.SchemaTokens()
	known := func(values []string, token string) bool {
		for _, value := range values {
			if value == token {
				return true
			}
		}
		return false
	}
	var requirements []privilegeRequirement
	newPropertyNames := make(map[string]struct{})
	unknownDynamicProperties := false
	appendRequirement := func(requirement privilegeRequirement) {
		for _, existing := range requirements {
			if existing == requirement {
				return
			}
		}
		requirements = append(requirements, requirement)
	}
	newLabelPrivilegeAdded := false
	for _, label := range tokens.Labels {
		if !known(knownLabels, label) {
			if !newLabelPrivilegeAdded {
				appendRequirement(privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW LABEL"})
				newLabelPrivilegeAdded = true
			}
			// Neo4j authorizes the creation of an unseen label token against the
			// wildcard graph selector. A label-specific CREATE grant only applies
			// once that token already exists, so require the broad selector as well
			// as the ordinary label-scoped CREATE requirement collected above.
			for _, graphRequirement := range graphRequirements {
				if graphRequirement.Scope == "GRAPH" && graphRequirement.Action == "CREATE" &&
					graphRequirement.EntityKind == "NODE" && graphRequirement.Element == label {
					graphRequirement.Element = "*"
					appendRequirement(graphRequirement)
				}
			}
			for index := range graphRequirements {
				requirement := &graphRequirements[index]
				if requirement.Scope == "GRAPH" && requirement.Action == "SET LABEL" &&
					requirement.EntityKind == "NODE" && requirement.Element == label {
					// A graph grant naming a label does not match a token that has
					// not been created yet. Neo4j requires the wildcard SET LABEL
					// selector for that write, in addition to CREATE NEW LABEL.
					requirement.Element = "*"
				}
			}
		}
	}
	for _, typ := range tokens.Types {
		if !known(knownTypes, typ) {
			requirements = append(requirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW TYPE"})
			break
		}
	}
	for _, property := range propertyNames {
		if !known(knownProperties, property) {
			newPropertyNames[property] = struct{}{}
			appendRequirement(privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"})
		}
	}
	if tokens.DynamicPropertyKey {
		newProperties, resolved := s.newDynamicPropertyTokens(cs, q, params)
		if !resolved {
			unknownDynamicProperties = true
			appendRequirement(privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"})
		} else if len(newProperties) > 0 {
			appendRequirement(privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"})
			for _, property := range newProperties {
				newPropertyNames[property] = struct{}{}
			}
		}
	}
	for index := range graphRequirements {
		requirement := &graphRequirements[index]
		if requirement.Scope != "GRAPH" || requirement.Action != "SET PROPERTY" {
			continue
		}
		_, newProperty := newPropertyNames[requirement.Property]
		if unknownDynamicProperties || newProperty {
			// Neo4j does not apply a property-specific graph privilege to a
			// property token that does not exist yet. Check the wildcard selector
			// instead; the database name-management privilege is checked above.
			requirement.Property = "*"
		}
	}
	return requirements
}

// newDynamicPropertyTokens compares a safe query execution on a disposable
// graph snapshot. Dynamic property writes use this to distinguish an existing
// property token (which needs only its graph SET PROPERTY grant) from a new
// token (which also needs the database-level CREATE NEW PROPERTY NAME grant).
// If the query cannot be safely preflighted, callers fail closed by requiring
// the database-level token privilege.
func (s *Server) newDynamicPropertyTokens(cs *connState, q *cypher.Query, params cypher.Params) ([]string, bool) {
	if !cypher.SafeForAuthorizationPreflight(q) {
		return nil, false
	}
	before, ok := s.authorizationGraphSnapshot(cs, q, params)
	if !ok || before == nil {
		return nil, false
	}
	after := graph.Clone(before)
	if _, err := cypher.ExecParams(after, q, params); err != nil {
		return nil, false
	}
	_, _, beforeProperties := graphSchemaTokens(before)
	_, _, afterProperties := graphSchemaTokens(after)
	existing := make(map[string]struct{}, len(beforeProperties))
	for _, property := range beforeProperties {
		existing[property] = struct{}{}
	}
	if selected, ok := s.authorizationDatabase(cs, q, params); ok {
		_, _, schemaProperties := selected.SchemaTokens()
		for _, property := range schemaProperties {
			existing[property] = struct{}{}
		}
	}
	var added []string
	for _, property := range afterProperties {
		if _, exists := existing[property]; !exists {
			added = append(added, property)
		}
	}
	return added, true
}

func deniedGraphReadIsPropertyMask(requirement privilegeRequirement) bool {
	return strings.EqualFold(requirement.Scope, "GRAPH") && strings.EqualFold(requirement.Action, "READ")
}

type dynamicWritePrivilegeKey struct {
	action string
	kind   string
}

type dynamicWritePrivilegeUse struct {
	dynamic bool
	broad   bool
}

func (s *Server) resolveDynamicWritePrivilegeRequirements(cs *connState, q *cypher.Query, source string, params cypher.Params, requirements []privilegeRequirement) ([]privilegeRequirement, bool) {
	if q == nil || !cypher.HasWrite(q) || !safeDynamicTokenPreflight(q, source, params) {
		return requirements, false
	}
	uses := dynamicWritePrivilegeUses(q)
	if len(uses) == 0 {
		return requirements, false
	}
	preflight, ok := s.authorizationGraphSnapshot(cs, q, params)
	if !ok {
		return requirements, false
	}
	before := preflight
	after := graph.Clone(before)
	if _, err := cypher.ExecParams(after, q, params); err != nil {
		return requirements, false
	}
	refinements := map[dynamicWritePrivilegeKey][]string{}
	for key, use := range uses {
		if !use.dynamic || use.broad {
			continue
		}
		tokens := dynamicWriteTokensChanged(key, before, after)
		if len(tokens) > 0 {
			refinements[key] = tokens
		}
	}
	if len(refinements) == 0 {
		return requirements, false
	}
	refined := make([]privilegeRequirement, 0, len(requirements)+4)
	targetElements := map[dynamicWritePrivilegeKey]map[string]bool{}
	for _, requirement := range requirements {
		key := dynamicWritePrivilegeKey{action: requirement.Action, kind: requirement.EntityKind}
		if requirement.Scope == "GRAPH" {
			if targetElements[key] == nil {
				targetElements[key] = map[string]bool{}
			}
			targetElements[key][requirement.TargetElement] = true
		}
		if requirement.Scope == "GRAPH" && requirement.Element == "*" {
			if _, replace := refinements[key]; replace {
				continue
			}
		}
		refined = append(refined, requirement)
	}
	for key, tokens := range refinements {
		for _, token := range tokens {
			targets := targetElements[key]
			if len(targets) == 0 {
				targets = map[string]bool{"": true}
			}
			for target := range targets {
				requirement := privilegeRequirement{
					Scope: "GRAPH", Action: key.action, EntityKind: key.kind,
					Element: token, TargetElement: target,
				}
				found := false
				for _, old := range refined {
					if old.Scope == requirement.Scope && old.Action == requirement.Action &&
						old.EntityKind == requirement.EntityKind && strings.EqualFold(old.Element, requirement.Element) &&
						strings.EqualFold(old.TargetElement, requirement.TargetElement) && old.Property == requirement.Property {
						found = true
						break
					}
				}
				if !found {
					refined = append(refined, requirement)
				}
			}
		}
	}
	return refined, true
}

func dynamicWritePrivilegeUses(q *cypher.Query) map[dynamicWritePrivilegeKey]dynamicWritePrivilegeUse {
	uses := map[dynamicWritePrivilegeKey]dynamicWritePrivilegeUse{}
	mark := func(action, kind string, dynamic, broad bool) {
		key := dynamicWritePrivilegeKey{action: action, kind: kind}
		use := uses[key]
		use.dynamic = use.dynamic || dynamic
		use.broad = use.broad || broad
		uses[key] = use
	}
	var patterns func([]cypher.Pattern, string)
	patterns = func(list []cypher.Pattern, action string) {
		for _, pattern := range list {
			if pattern.Quantified != nil {
				patterns([]cypher.Pattern{pattern.Quantified.Pattern}, action)
			}
			for _, element := range pattern.Elements {
				switch value := element.(type) {
				case cypher.NodeElem:
					dynamic := len(value.DynamicLabels) > 0 || len(labelExprDynamicExpressions(value.LabelExpr)) > 0
					broad := len(value.Labels) == 0 && !dynamic && len(labelExprNames(value.LabelExpr)) == 0
					mark(action, "NODE", dynamic, broad)
				case cypher.RelElem:
					dynamic := len(value.DynamicTypes) > 0
					broad := len(value.Types) == 0 && !dynamic
					mark(action, "RELATIONSHIP", dynamic, broad)
				}
			}
		}
	}
	var clauses func([]cypher.Clause)
	clauses = func(list []cypher.Clause) {
		for _, clause := range list {
			switch value := clause.(type) {
			case cypher.CreateClause:
				patterns(value.Patterns, "CREATE")
			case cypher.SetClause:
				for _, item := range value.Items {
					if item.Kind == cypher.SetAddLabels && len(item.DynamicLabels) > 0 {
						mark("SET LABEL", "NODE", true, false)
					}
				}
			case cypher.RemoveClause:
				for _, item := range value.Items {
					if !item.RemoveProp && len(item.DynamicLabels) > 0 {
						mark("REMOVE LABEL", "NODE", true, false)
					}
				}
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					clauses([]cypher.Clause{part})
				}
			case cypher.SubqueryClause:
				clauses(value.Clauses)
			case cypher.ForeachClause:
				clauses(value.Updates)
			}
		}
	}
	clauses(q.Clauses)
	if q.Union != nil {
		clauses(q.Union.Clauses)
	}
	return uses
}

func (s *Server) authorizationGraphSnapshot(cs *connState, q *cypher.Query, params cypher.Params) (*graph.Graph, bool) {
	if cs != nil && cs.remoteTxn != nil {
		return nil, false
	}
	if cs != nil && cs.txn != nil && cs.txn.Work != nil {
		return graph.Clone(cs.txn.Work), true
	}
	d, ok := s.authorizationDatabase(cs, q, params)
	if !ok || d == nil {
		return nil, false
	}
	return d.GraphSnapshot(), true
}

func (s *Server) authorizationDatabase(cs *connState, q *cypher.Query, params cypher.Params) (*db.DB, bool) {
	d, err := s.selectedDB(cs)
	if err != nil || d == nil {
		return nil, false
	}
	if useName, selected, resolveErr := cypher.ResolveUseDatabase(q, params); resolveErr == nil && selected {
		if s.manager != nil {
			if s.manager.IsRemoteAlias(useName) {
				return nil, false
			}
			d, err = s.manager.Get(useName)
		} else if !strings.EqualFold(useName, "gql") {
			return nil, false
		}
	}
	if err != nil || d == nil {
		return nil, false
	}
	return d, true
}

func dynamicWriteTokensChanged(key dynamicWritePrivilegeKey, before, after *graph.Graph) []string {
	tokens := map[string]bool{}
	if key.kind == "NODE" {
		beforeNodes := map[uint64]map[string]bool{}
		for _, node := range before.Nodes() {
			labels := map[string]bool{}
			for _, label := range node.Labels {
				labels[label] = true
			}
			beforeNodes[node.ID] = labels
		}
		for _, node := range after.Nodes() {
			previous, existed := beforeNodes[node.ID]
			for _, label := range node.Labels {
				changed := false
				switch key.action {
				case "CREATE":
					changed = !existed
				case "SET LABEL":
					changed = existed && !previous[label]
				case "REMOVE LABEL":
					changed = false
				}
				if changed {
					tokens[label] = true
				}
			}
		}
		if key.action == "REMOVE LABEL" {
			for _, node := range before.Nodes() {
				current := map[uint64]map[string]bool{}
				for _, afterNode := range after.Nodes() {
					if afterNode.ID == node.ID {
						currentLabels := map[string]bool{}
						for _, label := range afterNode.Labels {
							currentLabels[label] = true
						}
						current[node.ID] = currentLabels
						break
					}
				}
				for _, label := range node.Labels {
					if current[node.ID] != nil && !current[node.ID][label] {
						tokens[label] = true
					}
				}
			}
		}
	} else if key.kind == "RELATIONSHIP" && key.action == "CREATE" {
		beforeIDs := map[uint64]bool{}
		for _, rel := range before.Rels() {
			beforeIDs[rel.ID] = true
		}
		for _, rel := range after.Rels() {
			if !beforeIDs[rel.ID] {
				tokens[rel.Type] = true
			}
		}
	}
	result := make([]string, 0, len(tokens))
	for token := range tokens {
		result = append(result, token)
	}
	sort.Slice(result, func(i, j int) bool { return strings.ToLower(result[i]) < strings.ToLower(result[j]) })
	return result
}

type privilegeRequirement struct {
	Scope, Action, EntityKind, Element, Property, TargetElement string
	localAliasManagementOnly                                    bool
}

// restrictLocalAliasManagementInheritance keeps DATABASE MANAGEMENT from
// implicitly authorizing local alias operations. Neo4j permits that broader
// privilege for remote aliases; local aliases require ALIAS MANAGEMENT or
// the specific CREATE/ALTER/DROP ALIAS privilege.
func restrictLocalAliasManagementInheritance(requirements []privilegeRequirement, query string, manager *db.Manager) {
	query = strings.TrimSpace(query)
	localActions := map[string]bool{}
	switch {
	case createAliasRE.MatchString(query):
		match := createAliasRE.FindStringSubmatch(query)
		localActions["CREATE ALIAS"] = true
		if strings.HasPrefix(strings.ToUpper(query), "CREATE OR REPLACE ALIAS") {
			localActions["DROP ALIAS"] = aliasIsLocalOrUnknown(manager, unquoteAdminQualifiedIdentifier(match[1]))
		}
	case createRemoteAliasRE.MatchString(query):
		match := createRemoteAliasRE.FindStringSubmatch(query)
		if strings.HasPrefix(strings.ToUpper(query), "CREATE OR REPLACE ALIAS") {
			localActions["DROP ALIAS"] = aliasIsLocalOrUnknown(manager, unquoteAdminQualifiedIdentifier(match[1]))
		}
	case createOIDCRemoteAliasRE.MatchString(query):
		match := createOIDCRemoteAliasRE.FindStringSubmatch(query)
		if strings.HasPrefix(strings.ToUpper(query), "CREATE OR REPLACE ALIAS") {
			localActions["DROP ALIAS"] = aliasIsLocalOrUnknown(manager, unquoteAdminQualifiedIdentifier(match[1]))
		}
	case alterAliasRE.MatchString(query):
		match := alterAliasRE.FindStringSubmatch(query)
		localActions["ALTER ALIAS"] = aliasIsLocalOrUnknown(manager, unquoteAdminQualifiedIdentifier(match[1]))
	case dropAliasRE.MatchString(query):
		match := dropAliasRE.FindStringSubmatch(query)
		localActions["DROP ALIAS"] = aliasIsLocalOrUnknown(manager, unquoteAdminQualifiedIdentifier(match[1]))
	}
	for index := range requirements {
		requirements[index].localAliasManagementOnly = localActions[requirements[index].Action]
	}
}

func aliasIsLocalOrUnknown(manager *db.Manager, alias string) bool {
	return manager == nil || !manager.IsRemoteAlias(alias)
}

func adminPrivilegeRequirement(query string) (privilegeRequirement, bool) {
	query = normalizeCreateDatabaseTopologyOptions(query)
	query = showServerSingularRE.ReplaceAllString(query, `${1}SERVERS${2}`)
	upper := strings.ToUpper(strings.TrimSpace(query))
	if createAuthRuleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE AUTH RULE"}, true
	}
	if alterAuthRuleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "ALTER AUTH RULE"}, true
	}
	if dropAuthRuleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP AUTH RULE"}, true
	}
	if renameAuthRuleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "RENAME AUTH RULE"}, true
	}
	if showAuthRulePrivilegesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW PRIVILEGE"}, true
	}
	if showAuthRulesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW AUTH RULE"}, true
	}
	if isTagOnlyAlterUserCommand(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SET USER METADATA"}, true
	}
	if alterUserRemoveAuthRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SET AUTH"}, true
	}
	if showSupportedPrivilegesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW PRIVILEGE"}, true
	}
	if showSettingsRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW SETTING"}, true
	}
	if match := showFunctionsExecutableRE.FindStringSubmatch(query); len(match) == 3 && match[2] != "" && !strings.EqualFold(match[2], "CURRENT USER") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"}, true
	}
	if match := showProceduresExecutableRE.FindStringSubmatch(query); len(match) == 3 && match[2] != "" && !strings.EqualFold(match[2], "CURRENT USER") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"}, true
	}
	if showUserPrivilegesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW PRIVILEGE"}, true
	}
	if strings.HasPrefix(upper, "SHOW USERS") || strings.HasPrefix(upper, "SHOW CURRENT USER") {
		if showUsersAsCommandsRE.MatchString(query) {
			return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER CREDENTIALS"}, true
		}
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"}, true
	}
	if strings.HasPrefix(upper, "SHOW ") && showRolesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"}, true
	}
	if createRoleRE.MatchString(query) || createImmutableRoleRE.MatchString(query) || createReplaceRoleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE ROLE"}, true
	}
	if dropRoleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP ROLE"}, true
	}
	if renameRoleRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "RENAME ROLE"}, true
	}
	if showUserPrivilegesRE.MatchString(query) || showPrivilegesRE.MatchString(query) || strings.HasPrefix(upper, "SHOW ROLE ") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW PRIVILEGE"}, true
	}
	if strings.HasPrefix(upper, "SHOW DATABASE") || strings.HasPrefix(upper, "SHOW DEFAULT DATABASE") || strings.HasPrefix(upper, "SHOW HOME DATABASE") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW DATABASE"}, true
	}
	if strings.HasPrefix(upper, "CREATE USER") || createUserRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE USER"}, true
	}
	if strings.HasPrefix(upper, "ALTER USER") || strings.HasPrefix(upper, "ALTER CURRENT USER") {
		if alterUserPasswordRE.MatchString(query) {
			return privilegeRequirement{Scope: "DBMS", Action: "SET PASSWORDS"}, true
		}
		if alterUserAuthRE.MatchString(query) {
			return privilegeRequirement{Scope: "DBMS", Action: "SET AUTH"}, true
		}
		if alterUserStatusRE.MatchString(query) {
			return privilegeRequirement{Scope: "DBMS", Action: "SET USER STATUS"}, true
		}
		if alterUserHomeRE.MatchString(query) {
			return privilegeRequirement{Scope: "DBMS", Action: "SET USER HOME DATABASE"}, true
		}
		return privilegeRequirement{Scope: "DBMS", Action: "ALTER USER"}, true
	}
	if strings.HasPrefix(upper, "DROP USER") {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP USER"}, true
	}
	if renameUserRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "RENAME USER"}, true
	}
	if strings.HasPrefix(upper, "GRANT ROLE") {
		return privilegeRequirement{Scope: "DBMS", Action: "ASSIGN ROLE"}, true
	}
	if strings.HasPrefix(upper, "REVOKE ROLE") {
		return privilegeRequirement{Scope: "DBMS", Action: "REMOVE ROLE"}, true
	}
	if strings.HasPrefix(upper, "SHOW TRANSACTIONS") {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW TRANSACTION", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "TERMINATE TRANSACTION") {
		return privilegeRequirement{Scope: "DATABASE", Action: "TERMINATE TRANSACTION", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "SHOW SERVERS") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW SERVERS"}, true
	}
	if strings.HasPrefix(upper, "CREATE SERVER") {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE SERVER"}, true
	}
	if strings.HasPrefix(upper, "ENABLE SERVER") {
		return privilegeRequirement{Scope: "DBMS", Action: "ENABLE SERVER"}, true
	}
	if strings.HasPrefix(upper, "ALTER SERVER") {
		return privilegeRequirement{Scope: "DBMS", Action: "ALTER SERVER"}, true
	}
	if strings.HasPrefix(upper, "DROP SERVER") {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP SERVER"}, true
	}
	if strings.HasPrefix(upper, "RENAME SERVER") {
		return privilegeRequirement{Scope: "DBMS", Action: "RENAME SERVER"}, true
	}
	if reallocateDatabasesRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "REALLOCATE DATABASE"}, true
	}
	if deallocateServersRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "DEALLOCATE DATABASE"}, true
	}
	if strings.HasPrefix(upper, "GRANT ") || strings.HasPrefix(upper, "DENY ") {
		return privilegeRequirement{Scope: "DBMS", Action: "ASSIGN PRIVILEGE"}, true
	}
	if strings.HasPrefix(upper, "REVOKE ") {
		return privilegeRequirement{Scope: "DBMS", Action: "REMOVE PRIVILEGE"}, true
	}
	if showIndexQueryRE.MatchString(query) {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "SHOW ALIAS") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW ALIAS", Element: "*"}, true
	}
	if showConstraintQueryRE.MatchString(query) || strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW CONSTRAINT", Element: "*"}, true
	}
	if createOrReplaceDatabaseRE.MatchString(query) || createDatabaseRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE DATABASE", Element: "*"}, true
	}
	if match := createOrReplaceCompositeRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE COMPOSITE DATABASE", Element: normalizePrivilegeIdentifier(match[1])}, true
	}
	if match := createCompositeRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE COMPOSITE DATABASE", Element: normalizePrivilegeIdentifier(match[1])}, true
	}
	if match := dropCompositeRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP COMPOSITE DATABASE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := dropDatabaseRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP DATABASE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := startDatabaseRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "START", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := stopDatabaseRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "STOP", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := createOIDCRemoteAliasRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE ALIAS", Element: unquoteAdminIdentifier(match[2])}, true
	}
	if match := createRemoteAliasRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE ALIAS", Element: unquoteAdminIdentifier(match[2])}, true
	}
	if match := createAliasRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "CREATE ALIAS", Element: unquoteAdminIdentifier(match[2])}, true
	}
	if match := alterAliasRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "ALTER ALIAS", Element: unquoteAdminQualifiedIdentifier(match[1])}, true
	}
	if match := dropAliasRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DBMS", Action: "DROP ALIAS", Element: unquoteAdminQualifiedIdentifier(match[1])}, true
	}
	if match := alterAccessRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "SET DATABASE ACCESS", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := alterDatabaseTopologyRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "ALTER DATABASE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := alterDefaultLanguageRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "SET DATABASE DEFAULT LANGUAGE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := alterDatabaseOptionRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "ALTER DATABASE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if match := removeDatabaseOptionRE.FindStringSubmatch(query); match != nil {
		return privilegeRequirement{Scope: "DATABASE", Action: "ALTER DATABASE", Element: unquoteAdminIdentifier(match[1])}, true
	}
	if strings.HasPrefix(upper, "CREATE INDEX") || strings.HasPrefix(upper, "CREATE RANGE INDEX") ||
		strings.HasPrefix(upper, "CREATE TEXT INDEX") || strings.HasPrefix(upper, "CREATE POINT INDEX") ||
		strings.HasPrefix(upper, "CREATE LOOKUP INDEX") || strings.HasPrefix(upper, "CREATE FULLTEXT INDEX") ||
		strings.HasPrefix(upper, "CREATE VECTOR INDEX") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "DROP INDEX") || strings.HasPrefix(upper, "DROP RANGE INDEX") ||
		strings.HasPrefix(upper, "DROP TEXT INDEX") || strings.HasPrefix(upper, "DROP POINT INDEX") ||
		strings.HasPrefix(upper, "DROP LOOKUP INDEX") || strings.HasPrefix(upper, "DROP FULLTEXT INDEX") ||
		strings.HasPrefix(upper, "DROP VECTOR INDEX") {
		return privilegeRequirement{Scope: "DATABASE", Action: "DROP INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "CREATE CONSTRAINT") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE CONSTRAINT", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "DROP CONSTRAINT") {
		return privilegeRequirement{Scope: "DATABASE", Action: "DROP CONSTRAINT", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE CONSTRAINT", Element: "*"}, true
	}
	return privilegeRequirement{}, false
}

func userAlterPrivilegeRequirements(changes userAlterations) []privilegeRequirement {
	var requirements []privilegeRequirement
	add := func(action string) {
		requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: action})
	}
	if changes.passwordsPrivilege {
		add("SET PASSWORDS")
	}
	if changes.setAuth {
		add("SET AUTH")
	}
	if changes.suspended != nil {
		add("SET USER STATUS")
	}
	if changes.homeDatabase != nil {
		add("SET USER HOME DATABASE")
	}
	if len(changes.tagOperations) > 0 {
		add("SET USER METADATA")
	}
	return requirements
}

func compositeReplacementDropRequirement(manager *db.Manager, databaseName string) privilegeRequirement {
	action := "DROP COMPOSITE DATABASE"
	if manager != nil && manager.HasDatabase(databaseName) && !manager.IsCompositeDatabase(databaseName) {
		action = "DROP DATABASE"
	}
	return privilegeRequirement{Scope: "DBMS", Action: action, Element: databaseName}
}

func databaseManagementPrivilegeCanBeDBMSScoped(action string) bool {
	switch strings.ToUpper(strings.TrimSpace(action)) {
	case "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE":
		return true
	default:
		return false
	}
}

func createPatternPropertyRequirements(pattern cypher.Pattern, params cypher.Params) []privilegeRequirement {
	var requirements []privilegeRequirement
	seen := make(map[privilegeRequirement]struct{})
	add := func(kind, element, property string) {
		if element == "" {
			element = "*"
		}
		requirement := privilegeRequirement{Scope: "GRAPH", Action: "SET PROPERTY", EntityKind: kind, Element: element, Property: property}
		if _, exists := seen[requirement]; exists {
			return
		}
		seen[requirement] = struct{}{}
		requirements = append(requirements, requirement)
	}
	var visit func(cypher.Pattern)
	visit = func(current cypher.Pattern) {
		if current.Prefix != nil {
			visit(*current.Prefix)
		}
		if current.Quantified != nil {
			visit(current.Quantified.Pattern)
		}
		for _, element := range current.Elements {
			switch value := element.(type) {
			case cypher.NodeElem:
				labels := append([]string(nil), value.Labels...)
				if len(labels) == 0 && value.LabelExpr != nil {
					labels = labelExprNames(value.LabelExpr)
				}
				dynamicLabels := append([]cypher.Expr(nil), value.DynamicLabels...)
				dynamicLabels = append(dynamicLabels, labelExprDynamicExpressions(value.LabelExpr)...)
				if value.LabelExpr != nil && len(labelExprDynamicExpressions(value.LabelExpr)) > 0 && value.LabelExpr.Op != "dynamic" {
					labels = []string{"*"}
				} else if len(dynamicLabels) > 0 {
					if dynamic, known := resolveDynamicPrivilegeTokens(dynamicLabels, params); known {
						labels = append(labels, dynamic...)
					} else {
						labels = []string{"*"}
					}
				}
				if len(labels) == 0 {
					labels = []string{"*"}
				}
				for _, property := range createdPropertyKeys(value.Props, value.PropsMap, params) {
					for _, label := range labels {
						add("NODE", label, property)
					}
				}
			case cypher.RelElem:
				types := append([]string(nil), value.Types...)
				if len(value.DynamicTypes) > 0 {
					if dynamic, known := resolveDynamicPrivilegeTokens(value.DynamicTypes, params); known {
						types = append(types, dynamic...)
					} else {
						types = []string{"*"}
					}
				}
				if len(types) == 0 {
					types = []string{"*"}
				}
				for _, property := range createdPropertyKeys(value.Props, value.PropsMap, params) {
					for _, typ := range types {
						add("RELATIONSHIP", typ, property)
					}
				}
			}
		}
	}
	visit(pattern)
	return requirements
}

// createdPropertyKeys returns the property keys that CREATE sets on one element.
func createdPropertyKeys(properties map[string]cypher.Expr, parameter cypher.Expr, params cypher.Params) []string {
	if parameter != nil {
		keys, known := setMergePropertyKeys(parameter, params)
		if !known {
			return []string{"*"}
		}
		return keys
	}
	return slices.Sorted(maps.Keys(properties))
}

func queryPrivilegeRequirements(q *cypher.Query, source string, params cypher.Params) []privilegeRequirement {
	return queryPrivilegeRequirementsInternal(q, source, params, true)
}

func queryPrivilegeRequirementsInternal(q *cypher.Query, source string, params cypher.Params, collectNestedBranches bool) []privilegeRequirement {
	var requirements []privilegeRequirement
	variables := map[string]privilegeRequirement{}
	entityLists := map[string]privilegeRequirement{}
	var nextStageVariables map[string]privilegeRequirement
	var nextStageEntityLists map[string]privilegeRequirement
	var sequentialUnionEntitySelectors map[string][]privilegeRequirement
	bindVariable := func(name string, selector privilegeRequirement) {
		if name == "" {
			return
		}
		if _, alreadyBound := variables[name]; !alreadyBound {
			variables[name] = selector
		}
	}
	// A name can stand for several variables, one in each scope. `variables`
	// holds the ones in scope, for the writes. `history` holds all of them, for
	// the later expression pass, which does not follow the scopes.
	history := map[string][]privilegeRequirement{}
	remember := func() {
		for name, selector := range variables {
			if !slices.Contains(history[name], selector) {
				history[name] = append(history[name], selector)
			}
		}
	}
	add := func(action, kind, element, property string) {
		if len(element) == 0 {
			element = "*"
		}
		req := privilegeRequirement{Scope: "GRAPH", Action: action, EntityKind: kind, Element: element, Property: property}
		for _, old := range requirements {
			if old == req {
				return
			}
		}
		requirements = append(requirements, req)
	}
	addDynamic := func(action, kind string, expressions []cypher.Expr) []string {
		if len(expressions) == 0 {
			return nil
		}
		tokens, known := resolveDynamicPrivilegeTokens(expressions, params)
		if !known || len(tokens) == 0 {
			add(action, kind, "*", "")
			return nil
		}
		for _, token := range tokens {
			add(action, kind, token, "")
		}
		return tokens
	}
	targetSelectors := func(expression cypher.Expr) []privilegeRequirement {
		if variable, ok := expression.(cypher.VarExpr); ok {
			if selectors, found := sequentialUnionEntitySelectors[variable.Name]; found {
				return selectors
			}
		}
		return []privilegeRequirement{selectorForExpr(expression, variables)}
	}
	addForTarget := func(expression cypher.Expr, action, property string) {
		for _, selector := range targetSelectors(expression) {
			add(action, selector.EntityKind, selector.Element, property)
		}
	}
	addLabelForTarget := func(expression cypher.Expr, action, label string) {
		for _, selector := range targetSelectors(expression) {
			element := selector.Element
			if element == "" {
				element = "*"
			}
			requirement := privilegeRequirement{
				Scope: "GRAPH", Action: action, EntityKind: selector.EntityKind,
				Element: label, TargetElement: element,
			}
			found := false
			for _, old := range requirements {
				if old == requirement {
					found = true
					break
				}
			}
			if !found {
				requirements = append(requirements, requirement)
			}
		}
	}
	addDynamicLabelsForTarget := func(target cypher.Expr, action string, expressions []cypher.Expr) {
		if len(expressions) == 0 {
			return
		}
		tokens, known := resolveDynamicPrivilegeTokens(expressions, params)
		if !known || len(tokens) == 0 {
			tokens = []string{"*"}
		}
		for _, token := range tokens {
			addLabelForTarget(target, action, token)
		}
	}
	var pattern func(cypher.Pattern, string)
	pattern = func(p cypher.Pattern, action string) {
		if p.Prefix != nil {
			pattern(*p.Prefix, action)
		}
		if p.Quantified != nil {
			pattern(p.Quantified.Pattern, action)
		}
		for _, elem := range p.Elements {
			switch e := elem.(type) {
			case cypher.NodeElem:
				labels := e.Labels
				if len(labels) == 0 && e.LabelExpr != nil {
					labels = labelExprNames(e.LabelExpr)
					// A write needs the privileges on every node that the
					// expression can match, not on the labels that it names.
					if alternatives := labelExprAlternatives(e.LabelExpr); len(alternatives) == 1 {
						bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: alternatives[0]})
					} else if len(alternatives) > 1 {
						bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: "*"})
					}
				}
				dynamicLabels := append([]cypher.Expr(nil), e.DynamicLabels...)
				labelExprDynamic := labelExprDynamicExpressions(e.LabelExpr)
				complexDynamicLabelExpr := len(labelExprDynamic) > 0 && e.LabelExpr.Op != "dynamic"
				if complexDynamicLabelExpr {
					// A boolean label expression can include OR or negation; a
					// single extracted token would not describe the set it matches.
					// Require wildcard traversal rather than under-authorize it.
					add(action, "NODE", "*", "")
				} else {
					dynamicLabels = append(dynamicLabels, labelExprDynamic...)
				}
				// A repeated variable keeps its first binding. An unlabeled
				// occurrence of that same variable does not broaden the selector
				// to every node label: for example, (a:Person)-[:R]->(a) still
				// traverses the already-bound Person node, not an arbitrary node.
				if len(labels) == 0 && len(dynamicLabels) == 0 && e.Var != "" {
					if selector, found := variables[e.Var]; found && selector.EntityKind == "NODE" && selector.Element != "" {
						labels = []string{selector.Element}
					}
				}
				if len(labels) == 0 && len(dynamicLabels) == 0 {
					labels = []string{"*"}
				}
				for _, label := range labels {
					add(action, "NODE", label, "")
					bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: label})
				}
				dynamicNames := addDynamic(action, "NODE", dynamicLabels)
				if len(dynamicNames) > 1 && e.LabelExpr != nil && e.LabelExpr.DynamicMode == "any" {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: "*"})
				}
				for _, label := range dynamicNames {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: label})
				}
				if complexDynamicLabelExpr && e.Var != "" {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: "*"})
				} else if len(dynamicLabels) > 0 && e.Var != "" {
					if _, known := resolveDynamicPrivilegeTokens(dynamicLabels, params); !known {
						bindVariable(e.Var, privilegeRequirement{EntityKind: "NODE", Element: "*"})
					}
				}
				if action == "TRAVERSE" {
					propertyLabels := append([]string(nil), labels...)
					if complexDynamicLabelExpr {
						propertyLabels = []string{"*"}
					} else if len(dynamicLabels) > 0 {
						if dynamicNames, known := resolveDynamicPrivilegeTokens(dynamicLabels, params); known {
							propertyLabels = append(propertyLabels, dynamicNames...)
						} else {
							propertyLabels = []string{"*"}
						}
					}
					for key := range e.Props {
						for _, label := range propertyLabels {
							add("READ", "NODE", label, key)
						}
					}
				}
			case cypher.RelElem:
				types := e.Types
				if len(types) == 0 && len(e.DynamicTypes) == 0 {
					types = []string{"*"}
				}
				if len(types)+len(e.DynamicTypes) > 1 {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"})
				}
				for _, typ := range types {
					add(action, "RELATIONSHIP", typ, "")
					bindVariable(e.Var, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: typ})
				}
				dynamicNames := addDynamic(action, "RELATIONSHIP", e.DynamicTypes)
				if len(dynamicNames) > 1 {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"})
				}
				for _, typ := range dynamicNames {
					bindVariable(e.Var, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: typ})
				}
				if len(e.DynamicTypes) > 0 && e.Var != "" {
					if _, known := resolveDynamicPrivilegeTokens(e.DynamicTypes, params); !known {
						bindVariable(e.Var, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"})
					}
				}
				if action == "TRAVERSE" {
					propertyTypes := append([]string(nil), types...)
					if len(e.DynamicTypes) > 0 {
						if dynamicTypes, known := resolveDynamicPrivilegeTokens(e.DynamicTypes, params); known {
							propertyTypes = append(propertyTypes, dynamicTypes...)
						} else {
							propertyTypes = []string{"*"}
						}
					}
					for key := range e.Props {
						for _, typ := range propertyTypes {
							add("READ", "RELATIONSHIP", typ, key)
						}
					}
				}
			}
		}
	}
	bindPathEntityLists := func(p cypher.Pattern) {
		if p.PathVar == "" {
			return
		}
		nodes, relationships := cypher25PathEntityListSelectors(p, params)
		if nodes.EntityKind != "" {
			entityLists[cypher25PathEntityListKey(p.PathVar, "nodes")] = nodes
		}
		if relationships.EntityKind != "" {
			entityLists[cypher25PathEntityListKey(p.PathVar, "relationships")] = relationships
		}
	}
	// keepOutputSelectors drops the columns of an earlier UNION that a WITH
	// does not pass on under the same name.
	keepOutputSelectors := func(projection cypher.Projection) {
		kept := map[string][]privilegeRequirement{}
		if projection.Star {
			maps.Copy(kept, sequentialUnionEntitySelectors)
		}
		for _, item := range projection.Items {
			variable, direct := item.Expr.(cypher.VarExpr)
			if item.Alias != "" {
				delete(kept, item.Alias)
			}
			if !direct || item.Alias != "" && item.Alias != variable.Name {
				continue
			}
			if selectors, found := sequentialUnionEntitySelectors[variable.Name]; found {
				kept[variable.Name] = selectors
			}
		}
		sequentialUnionEntitySelectors = kept
	}
	var clauses func([]cypher.Clause)
	// subquery analyses a CALL subquery and returns the variables that it adds.
	var subquery func(cypher.SubqueryClause) map[string]privilegeRequirement
	subquery = func(c cypher.SubqueryClause) map[string]privilegeRequirement {
		if len(c.Clauses) == 0 {
			return nil
		}
		switch first := c.Clauses[0].(type) {
		case cypher.UseClause:
			// This subquery runs against its own database. The routed
			// authorization hook evaluates its graph requirements there.
			// Remove its text too, so property references do not bind to
			// same-named variables in the caller's graph scope.
			return nil
		case cypher.UnionClause:
			var exported map[string]privilegeRequirement
			for index, part := range first.Parts() {
				if selectors := subquery(part); index == 0 {
					exported = selectors
				} else {
					exported = commonSelectors(exported, selectors)
				}
			}
			return exported
		}
		outer, outerLists, outerOutputs := variables, entityLists, sequentialUnionEntitySelectors
		remember()
		inner := subqueryImports(c, outer)
		entityLists = subqueryImports(c, outerLists)
		sequentialUnionEntitySelectors = subqueryImports(c, outerOutputs)
		exported := subqueryExports(c.Clauses, func(list []cypher.Clause) map[string]privilegeRequirement {
			variables = maps.Clone(inner)
			clauses(list)
			remember()
			return variables
		})
		variables, entityLists, sequentialUnionEntitySelectors = outer, outerLists, outerOutputs
		return exported
	}
	clauses = func(list []cypher.Clause) {
		for index, clause := range list {
			switch c := clause.(type) {
			case cypher.MatchClause:
				for _, p := range c.Patterns {
					pattern(p, "TRAVERSE")
					bindPathEntityLists(p)
				}
			case cypher.CreateClause:
				for _, p := range c.Patterns {
					pattern(p, "CREATE")
					bindPathEntityLists(p)
					for _, requirement := range createPatternPropertyRequirements(p, params) {
						add(requirement.Action, requirement.EntityKind, requirement.Element, requirement.Property)
					}
				}
			case cypher.LetClause:
				entityBindings := cypher25EntityAliasBindings(c, variables, entityLists)
				listBindings := cypher25EntityListBindings(c, variables, entityLists)
				for _, item := range c.Items {
					clearCypher25PathEntityListBindings(entityLists, item.Alias)
				}
				for name, selector := range entityBindings {
					bindVariable(name, selector)
				}
				for name, selector := range listBindings {
					entityLists[name] = selector
				}
			case cypher.WithClause:
				entityBindings := cypher25EntityAliasBindings(c, variables, entityLists)
				listBindings := cypher25EntityListBindings(c, variables, entityLists)
				for _, item := range c.Items {
					name := item.Alias
					if variable, ok := item.Expr.(cypher.VarExpr); name == "" && ok {
						name = variable.Name
					}
					clearCypher25PathEntityListBindings(entityLists, name)
				}
				// Only the projected names stay in scope.
				remember()
				keepOutputSelectors(c.Projection)
				variables = entityBindings
				entityLists = listBindings
			case cypher.ForClause:
				bindings := cypher25EntityAliasBindings(c, variables, entityLists)
				clearCypher25PathEntityListBindings(entityLists, c.Var)
				for name, selector := range bindings {
					bindVariable(name, selector)
				}
			case cypher.UnwindClause:
				for name, selector := range cypher25EntityAliasBindings(cypher.ForClause{Var: c.As, List: c.Expr}, variables, entityLists) {
					bindVariable(name, selector)
				}
			case cypher.CallClause:
				for name, selector := range procedureEntityYieldBindings(c) {
					if existing, found := variables[name]; found && existing != selector {
						selector = privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}
					}
					variables[name] = selector
				}
				switch strings.ToLower(c.Proc) {
				case "db.create.setnodevectorproperty", "db.create.setrelationshipvectorproperty", "db.create.setvectorproperty":
					if len(c.Args) != 3 {
						add("WRITE", "ELEMENT", "*", "")
						break
					}
					property, known := resolveDynamicPropertyName(c.Args[1], params)
					if !known {
						property = "*"
					}
					addForTarget(c.Args[0], "SET PROPERTY", property)
				case "db.createlabel":
					requirements = append(requirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW LABEL"})
				case "db.createrelationshiptype":
					requirements = append(requirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW TYPE"})
				case "db.createproperty":
					requirements = append(requirements, privilegeRequirement{Scope: "DATABASE", Action: "CREATE NEW PROPERTY NAME"})
				default:
					if cypher.ProcedureWritesGraph(c.Proc) {
						add("WRITE", "ELEMENT", "*", "")
					}
				}
			case cypher.MergeClause:
				// MERGE requires the compound privilege's component capabilities.
				// Keeping them as separate requirements both permits equivalent
				// combinations of grants and preserves property/entity restrictions.
				pattern(c.Pattern, "TRAVERSE")
				pattern(c.Pattern, "CREATE")
				bindPathEntityLists(c.Pattern)
				for _, requirement := range createPatternPropertyRequirements(c.Pattern, params) {
					add(requirement.Action, requirement.EntityKind, requirement.Element, requirement.Property)
				}
				// ON MATCH/ON CREATE assignments are write operations too. They
				// cannot be inferred from the property reads in their expressions:
				// a constant assignment, for example, has no read requirement at all.
				for _, requirement := range mergeSetPrivilegeRequirements(append(append([]cypher.SetItem(nil), c.OnMatch...), c.OnCreate...), params, targetSelectors) {
					add(requirement.Action, requirement.EntityKind, requirement.Element, requirement.Property)
				}
			case cypher.DeleteClause:
				for _, item := range c.Items {
					if _, ok := item.(cypher.VarExpr); !ok {
						// The element comes from a list or a map.
						add("DELETE", "ELEMENT", "*", "")
						continue
					}
					addForTarget(item, "DELETE", "")
				}
			case cypher.SetClause:
				for _, item := range c.Items {
					switch item.Kind {
					case cypher.SetAddLabels:
						for _, label := range item.Labels {
							addLabelForTarget(item.Target, "SET LABEL", label)
						}
						addDynamicLabelsForTarget(item.Target, "SET LABEL", item.DynamicLabels)
					case cypher.SetProp:
						property := item.Key
						if item.DynamicKey != nil {
							if resolved, ok := resolveDynamicPropertyName(item.DynamicKey, params); ok {
								property = resolved
							} else {
								// Unknown row-dependent keys must require a wildcard property
								// grant; an empty property requirement would match every
								// property-scoped privilege.
								property = "*"
							}
						}
						addForTarget(item.Target, "SET PROPERTY", property)
					case cypher.SetAllProps, cypher.SetMergeProps:
						if item.Kind == cypher.SetAllProps {
							props := []string{"*"}
							if mapping, ok := item.Value.(cypher.MapExpr); ok && len(mapping.Keys) > 0 {
								props = mapping.Keys
							}
							for _, property := range props {
								addForTarget(item.Target, "SET PROPERTY", property)
							}
						} else {
							for _, requirement := range mergeSetPrivilegeRequirements([]cypher.SetItem{item}, params, targetSelectors) {
								add(requirement.Action, requirement.EntityKind, requirement.Element, requirement.Property)
							}
						}
					}
				}
			case cypher.RemoveClause:
				for _, item := range c.Items {
					if item.RemoveProp {
						addForTarget(item.Target, "REMOVE PROPERTY", item.Key)
					} else {
						for _, label := range item.Labels {
							addLabelForTarget(item.Target, "REMOVE LABEL", label)
						}
						addDynamicLabelsForTarget(item.Target, "REMOVE LABEL", item.DynamicLabels)
					}
				}
			case cypher.ReturnClause:
				if index+1 < len(list) {
					if _, continues := list[index+1].(cypher.NextClause); continues {
						nextStageVariables = map[string]privilegeRequirement{}
						nextStageEntityLists = cypher25EntityListBindings(c, variables, entityLists)
						if c.Projection.Star {
							for name, selector := range variables {
								nextStageVariables[name] = selector
							}
						}
						for _, item := range c.Projection.Items {
							variable, ok := item.Expr.(cypher.VarExpr)
							if !ok {
								continue
							}
							selector, exists := variables[variable.Name]
							if !exists {
								continue
							}
							name := item.Alias
							if name == "" {
								name = variable.Name
							}
							nextStageVariables[name] = selector
						}
					}
				}
			case cypher.NextClause:
				remember()
				variables = nextStageVariables
				if variables == nil {
					variables = map[string]privilegeRequirement{}
				}
				entityLists = nextStageEntityLists
				if entityLists == nil {
					entityLists = map[string]privilegeRequirement{}
				}
				nextStageVariables = nil
				nextStageEntityLists = nil
			case cypher.UnionClause:
				for _, part := range c.Parts() {
					subquery(part)
				}
			case cypher.SubqueryClause:
				for name, selector := range subquery(c) {
					bindVariable(name, selector)
				}
			case cypher.ConditionalClause:
				collectBranch := func(branch *cypher.Query) {
					for _, requirement := range queryPrivilegeRequirementsInternal(branch, source, params, true) {
						add(requirement.Action, requirement.EntityKind, requirement.Element, requirement.Property)
					}
				}
				for _, branch := range conditionalAuthorizationBranches(c, params) {
					collectBranch(branch)
				}
			case cypher.ForeachClause:
				outer, outerLists := variables, entityLists
				remember()
				variables, entityLists = maps.Clone(outer), maps.Clone(outerLists)
				delete(variables, c.Var)
				for name, selector := range cypher25EntityAliasBindings(cypher.ForClause{Var: c.Var, List: c.List}, outer, outerLists) {
					variables[name] = selector
				}
				for _, update := range c.Updates {
					// The clause can declare outer variables again.
					for _, name := range cypher.DeclaredVariables(update) {
						delete(variables, name)
					}
					clauses([]cypher.Clause{update})
					remember()
				}
				variables, entityLists = outer, outerLists
			}
		}
	}
	if q != nil {
		clauses(q.Clauses)
		if q.Union != nil {
			// Each part of a UNION has its own variables.
			remember()
			variables, entityLists = map[string]privilegeRequirement{}, map[string]privilegeRequirement{}
			nextStageVariables, nextStageEntityLists = nil, nil
			clauses(q.Union.Clauses)
		}
		if q.NextQuery != nil {
			remember()
			variables, entityLists = map[string]privilegeRequirement{}, map[string]privilegeRequirement{}
			sequentialUnionEntitySelectors = queryOutputEntitySelectors(q, params)
			for name, selectors := range sequentialUnionEntitySelectors {
				if len(selectors) == 1 {
					variables[name] = selectors[0]
				} else if len(selectors) > 1 {
					// Keep write-side checks fail-closed when the same exported
					// column can contain several entity kinds across UNION arms.
					variables[name] = privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}
				}
			}
			clauses(q.NextQuery.Clauses)
		}
		// The fast path above handles a plain UNION's right-hand clauses in
		// the current scope so returned entity aliases can flow to NEXT. Also
		// walk grouped and nested branches independently: a braced UnionLeft
		// does not appear in q.Clauses, and every syntactic branch must require
		// its own read/write privileges even when its rows are later discarded.
		seenNested := make(map[privilegeRequirement]bool, len(requirements))
		for _, requirement := range requirements {
			seenNested[requirement] = true
		}
		if collectNestedBranches {
			pending := []*cypher.Query{q.UnionLeft, q.Union}
			if q.NextQuery != nil {
				pending = append(pending, q.NextQuery.UnionLeft, q.NextQuery.Union)
			}
			for len(pending) > 0 {
				nested := pending[len(pending)-1]
				pending = pending[:len(pending)-1]
				if nested == nil {
					continue
				}
				for _, requirement := range queryPrivilegeRequirementsInternal(nested, source, params, false) {
					if !seenNested[requirement] {
						seenNested[requirement] = true
						requirements = append(requirements, requirement)
					}
				}
				pending = append(pending, nested.UnionLeft, nested.Union)
			}
		}
	}
	// The expression pass sees every variable of a name.
	remember()
	variables = map[string]privilegeRequirement{}
	for name, selectors := range history {
		variables[name] = selectors[0]
		if len(selectors) > 1 {
			variables[name] = privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}
		}
	}
	// Collect property reads from expression ASTs rather than scanning query
	// text: the latter mistakes write targets such as `SET n.secret = ...` for
	// reads and can incorrectly require both READ and SET PROPERTY privileges.
	var visitClauseExpressions func([]cypher.Clause)
	var visitQueryExpressions func(*cypher.Query)
	var visitPatternExpressions func(cypher.Pattern)
	addPropertyRead := func(target cypher.Expr, property string) {
		variable, ok := target.(cypher.VarExpr)
		if !ok {
			return
		}
		selectors := append(slices.Clone(sequentialUnionEntitySelectors[variable.Name]), history[variable.Name]...)
		for _, selector := range selectors {
			add("READ", selector.EntityKind, selector.Element, property)
		}
		if len(selectors) != 0 {
			return
		}
		if selector, found := variables[variable.Name]; found {
			add("READ", selector.EntityKind, selector.Element, property)
		}
	}
	var patternBoundVariables func(cypher.Pattern, map[string]bool)
	patternBoundVariables = func(p cypher.Pattern, names map[string]bool) {
		if p.PathVar != "" {
			names[p.PathVar] = true
		}
		if p.SubpathVar != "" {
			names[p.SubpathVar] = true
		}
		if p.Prefix != nil {
			patternBoundVariables(*p.Prefix, names)
		}
		if p.Quantified != nil {
			patternBoundVariables(p.Quantified.Pattern, names)
		}
		for _, elem := range p.Elements {
			switch value := elem.(type) {
			case cypher.NodeElem:
				if value.Var != "" {
					names[value.Var] = true
				}
			case cypher.RelElem:
				if value.Var != "" {
					names[value.Var] = true
				}
			}
		}
	}
	withPatternVariableScope := func(patternValue cypher.Pattern, visit func()) {
		saved := variables
		local := make(map[string]privilegeRequirement, len(saved))
		for name, selector := range saved {
			local[name] = selector
		}
		bound := map[string]bool{}
		patternBoundVariables(patternValue, bound)
		savedHistory := history
		history = maps.Clone(history)
		for name := range bound {
			delete(local, name)
			delete(history, name)
		}
		variables = local
		visit()
		variables = saved
		history = savedHistory
	}
	var visitExpr func(cypher.Expr)
	visitExpr = func(expression cypher.Expr) {
		switch e := expression.(type) {
		case cypher.PropExpr:
			addPropertyRead(e.Target, e.Key)
			visitExpr(e.Target)
		case cypher.IndexExpr:
			visitExpr(e.Target)
			visitExpr(e.Index)
		case cypher.SliceExpr:
			visitExpr(e.Target)
			visitExpr(e.From)
			visitExpr(e.To)
		case cypher.ListExpr:
			for _, value := range e.Elems {
				visitExpr(value)
			}
		case cypher.MapExpr:
			for _, value := range e.Vals {
				visitExpr(value)
			}
		case cypher.MapProjectionExpr:
			visitExpr(e.Source)
			for _, entry := range e.Entries {
				if entry.Shorthand {
					addPropertyRead(e.Source, entry.Key)
				}
				if entry.All {
					addPropertyRead(e.Source, "*")
				}
				visitExpr(entry.Expr)
			}
		case cypher.ListCompExpr:
			visitExpr(e.In)
			visitExpr(e.Where)
			visitExpr(e.Result)
		case cypher.MapCompExpr:
			visitExpr(e.In)
			visitExpr(e.Where)
			visitExpr(e.Key)
			visitExpr(e.Value)
		case cypher.PatternCompExpr:
			withPatternVariableScope(e.Pattern, func() {
				pattern(e.Pattern, "TRAVERSE")
				visitPatternExpressions(e.Pattern)
				visitExpr(e.Where)
				visitExpr(e.Result)
			})
		case cypher.PatternExpr:
			withPatternVariableScope(e.Pattern, func() {
				pattern(e.Pattern, "TRAVERSE")
				visitPatternExpressions(e.Pattern)
			})
		case cypher.CaseExpr:
			visitExpr(e.Operand)
			for _, branch := range e.Whens {
				visitExpr(branch.When)
				for _, comparison := range branch.Comparisons {
					visitExpr(comparison.Value)
					for _, dynamic := range labelExprDynamicExpressions(comparison.Labeled) {
						visitExpr(dynamic)
					}
				}
				visitExpr(branch.Then)
			}
			visitExpr(e.Else)
		case cypher.BinExpr:
			visitExpr(e.L)
			visitExpr(e.R)
		case cypher.UnExpr:
			visitExpr(e.X)
		case cypher.CallExpr:
			for _, argument := range e.Args {
				visitExpr(argument)
			}
		case cypher.ExistsExpr:
			visitExpr(e.Arg)
		case cypher.PredCallExpr:
			visitExpr(e.List)
			visitExpr(e.Where)
		case cypher.SubqueryExpr:
			savedVariables := variables
			localVariables := make(map[string]privilegeRequirement, len(savedVariables))
			for name, selector := range savedVariables {
				localVariables[name] = selector
			}
			savedNextStageVariables := nextStageVariables
			savedHistory, savedEntityLists := history, entityLists
			history, entityLists = maps.Clone(history), maps.Clone(entityLists)
			variables = localVariables
			nextStageVariables = nil
			clauses(e.Clauses)
			remember()
			visitClauseExpressions(e.Clauses)
			history, entityLists = savedHistory, savedEntityLists
			variables = savedVariables
			nextStageVariables = savedNextStageVariables
		case cypher.ReduceExpr:
			visitExpr(e.Init)
			visitExpr(e.List)
			visitExpr(e.Body)
		case cypher.AllReduceExpr:
			visitExpr(e.Init)
			visitExpr(e.List)
			visitExpr(e.Step)
			visitExpr(e.Predicate)
		case cypher.LabeledExpr:
			visitExpr(e.Value)
		case cypher.TypePredicate:
			visitExpr(e.Value)
		}
	}
	visitPatternExpressions = func(p cypher.Pattern) {
		visitExpr(p.PathSelectorCountExpr)
		visitExpr(p.Where)
		if p.Prefix != nil {
			visitPatternExpressions(*p.Prefix)
		}
		if p.Quantified != nil {
			visitPatternExpressions(p.Quantified.Pattern)
			visitExpr(p.Quantified.Where)
		}
		for _, elem := range p.Elements {
			switch e := elem.(type) {
			case cypher.NodeElem:
				visitExpr(e.Where)
				for _, value := range e.Props {
					visitExpr(value)
				}
				for _, value := range e.DynamicLabels {
					visitExpr(value)
				}
			case cypher.RelElem:
				visitExpr(e.Where)
				for _, value := range e.Props {
					visitExpr(value)
				}
				for _, value := range e.DynamicTypes {
					visitExpr(value)
				}
			}
		}
	}
	var visitProjection func(cypher.Projection)
	visitProjection = func(projection cypher.Projection) {
		for _, item := range projection.Items {
			visitExpr(item.Expr)
		}
		for _, expression := range projection.GroupBy {
			visitExpr(expression)
		}
		if projection.Order != nil {
			for _, item := range projection.Order.Items {
				visitExpr(item.Expr)
			}
		}
		visitExpr(projection.Skip)
		visitExpr(projection.Limit)
		visitExpr(projection.Where)
	}
	visitClauseExpressions = func(list []cypher.Clause) {
		for _, clause := range list {
			switch c := clause.(type) {
			case cypher.MatchClause:
				for _, p := range c.Patterns {
					visitPatternExpressions(p)
				}
				visitExpr(c.Where)
				visitExpr(c.QuantifiedPruneWhere)
				if c.Search != nil {
					visitExpr(c.Search.Query)
					visitExpr(c.Search.Where)
					visitExpr(c.Search.Analyzer)
					visitExpr(c.Search.Skip)
					visitExpr(c.Search.Limit)
				}
				for _, byVariable := range c.IndexPredicates {
					for _, value := range byVariable {
						visitExpr(value)
					}
				}
				for _, byVariable := range c.IndexMembershipPredicates {
					for _, value := range byVariable {
						visitExpr(value)
					}
				}
				for _, byVariable := range c.RangeIndexPredicates {
					for _, value := range byVariable {
						visitExpr(value.Value)
					}
				}
				for _, byVariable := range c.SpatialIndexPredicates {
					for _, value := range byVariable {
						visitExpr(value.Point)
						visitExpr(value.LowerLeft)
						visitExpr(value.UpperRight)
						visitExpr(value.Radius)
					}
				}
			case cypher.ReturnClause:
				visitProjection(c.Projection)
			case cypher.WithClause:
				visitProjection(c.Projection)
			case cypher.WhereClause:
				visitExpr(c.Expr)
			case cypher.UnwindClause:
				visitExpr(c.Expr)
			case cypher.LoadCSVClause:
				visitExpr(c.URL)
				visitExpr(c.FieldTerminator)
			case cypher.LetClause:
				for _, item := range c.Items {
					visitExpr(item.Expr)
				}
			case cypher.ForClause:
				visitExpr(c.List)
			case cypher.FilterClause:
				visitExpr(c.Expr)
			case cypher.CallClause:
				for _, argument := range c.Args {
					visitExpr(argument)
				}
			case cypher.ForeachClause:
				visitExpr(c.List)
				visitClauseExpressions(c.Updates)
			case cypher.MergeClause:
				for _, item := range append(append([]cypher.SetItem(nil), c.OnMatch...), c.OnCreate...) {
					visitExpr(item.Value)
					visitExpr(item.DynamicKey)
				}
			case cypher.SetClause:
				for _, item := range c.Items {
					visitExpr(item.Value)
					visitExpr(item.DynamicKey)
				}
			case cypher.UnionClause:
				for _, part := range c.Parts() {
					visitClauseExpressions([]cypher.Clause{part})
				}
			case cypher.SubqueryClause:
				if len(c.Clauses) > 0 {
					if _, routed := c.Clauses[0].(cypher.UseClause); routed {
						continue
					}
				}
				visitClauseExpressions(c.Clauses)
				visitExpr(c.BatchSize)
				visitExpr(c.Concurrency)
				visitExpr(c.RetryFor)
				for _, expression := range c.DisjointBy {
					visitExpr(expression)
				}
			case cypher.ConditionalClause:
				for _, branch := range c.Branches {
					visitExpr(branch.Condition)
					visitQueryExpressions(branch.Query)
				}
				visitQueryExpressions(c.Else)
			}
		}
	}
	visitQueryExpressions = func(query *cypher.Query) {
		if query == nil {
			return
		}
		visitClauseExpressions(query.Clauses)
		visitQueryExpressions(query.UnionLeft)
		visitQueryExpressions(query.Union)
		visitQueryExpressions(query.NextQuery)
	}
	visitQueryExpressions(q)
	return requirements
}

// conditionalAuthorizationBranches selects a statically known WHEN arm so an
// unselected branch does not impose graph privileges. When a condition depends
// on row data (or cannot be evaluated safely during preflight), every remaining
// reachable arm is returned and authorization remains fail-closed.
func conditionalAuthorizationBranches(clause cypher.ConditionalClause, params cypher.Params) []*cypher.Query {
	for index, branch := range clause.Branches {
		value, constant, err := cypher.EvaluateConstantExpression(branch.Condition, params)
		condition, isBoolean := value.(bool)
		if !constant || err != nil || !isBoolean {
			branches := make([]*cypher.Query, 0, len(clause.Branches)-index+1)
			for _, possible := range clause.Branches[index:] {
				branches = append(branches, possible.Query)
			}
			if clause.Else != nil {
				branches = append(branches, clause.Else)
			}
			return branches
		}
		if condition {
			return []*cypher.Query{branch.Query}
		}
	}
	if clause.Else != nil {
		return []*cypher.Query{clause.Else}
	}
	return nil
}

func mergeSetPrivilegeRequirements(items []cypher.SetItem, params cypher.Params, targetSelectors func(cypher.Expr) []privilegeRequirement) []privilegeRequirement {
	var requirements []privilegeRequirement
	add := func(action string, selector privilegeRequirement, property string) {
		element := selector.Element
		if element == "" {
			element = "*"
		}
		requirements = append(requirements, privilegeRequirement{
			Scope: "GRAPH", Action: action, EntityKind: selector.EntityKind, Element: element, Property: property,
		})
	}
	addLabel := func(target cypher.Expr, label string) {
		for _, selector := range targetSelectors(target) {
			element := selector.Element
			if element == "" {
				element = "*"
			}
			requirements = append(requirements, privilegeRequirement{
				Scope: "GRAPH", Action: "SET LABEL", EntityKind: selector.EntityKind,
				Element: label, TargetElement: element,
			})
		}
	}
	for _, item := range items {
		switch item.Kind {
		case cypher.SetAddLabels:
			for _, label := range item.Labels {
				addLabel(item.Target, label)
			}
			if len(item.DynamicLabels) > 0 {
				labels, known := resolveDynamicPrivilegeTokens(item.DynamicLabels, params)
				if !known || len(labels) == 0 {
					labels = []string{"*"}
				}
				for _, label := range labels {
					addLabel(item.Target, label)
				}
			}
		case cypher.SetProp:
			property := item.Key
			if item.DynamicKey != nil {
				if resolved, ok := resolveDynamicPropertyName(item.DynamicKey, params); ok {
					property = resolved
				} else {
					property = "*"
				}
			}
			for _, selector := range targetSelectors(item.Target) {
				add("SET PROPERTY", selector, property)
			}
		case cypher.SetAllProps:
			properties := []string{"*"}
			if value, ok := item.Value.(cypher.MapExpr); ok && len(value.Keys) > 0 {
				properties = value.Keys
			}
			for _, selector := range targetSelectors(item.Target) {
				for _, property := range properties {
					add("SET PROPERTY", selector, property)
				}
			}
		case cypher.SetMergeProps:
			properties, known := setMergePropertyKeys(item.Value, params)
			if !known {
				properties = []string{"*"}
			}
			for _, selector := range targetSelectors(item.Target) {
				for _, property := range properties {
					add("SET PROPERTY", selector, property)
				}
			}
		}
	}
	return requirements
}

// setMergePropertyKeys returns the exact keys SET entity += map can modify
// when its map is safely evaluable from literals and query parameters. Unlike
// SET entity = map, += never removes keys omitted from the map, so an exact
// key set is sufficient for authorization. Unknown or non-map expressions
// remain fail-closed through a wildcard SET PROPERTY requirement.
func setMergePropertyKeys(expression cypher.Expr, params cypher.Params) ([]string, bool) {
	if literal, ok := expression.(cypher.MapExpr); ok {
		keys := append([]string(nil), literal.Keys...)
		sort.Strings(keys)
		return keys, true
	}
	value, constant, err := cypher.EvaluateConstantExpression(expression, params)
	if err != nil || !constant {
		return nil, false
	}
	var keys []string
	switch properties := value.(type) {
	case map[string]any:
		keys = make([]string, 0, len(properties))
		for key := range properties {
			keys = append(keys, key)
		}
	case map[string]string:
		keys = make([]string, 0, len(properties))
		for key := range properties {
			keys = append(keys, key)
		}
	default:
		return nil, false
	}
	sort.Strings(keys)
	return keys, true
}

// procedureEntityYieldBindings carries declared NODE and RELATIONSHIP output
// types into the following query clauses. Procedures do not declare graph
// labels/types, so the element selector deliberately remains wildcard.
func procedureEntityYieldBindings(clause cypher.CallClause) map[string]privilegeRequirement {
	bindings := make(map[string]privilegeRequirement)
	if !clause.InQuery {
		return bindings
	}
	outputs, ok := cypher.ProcedureReturnDescription(clause.Proc)
	if !ok {
		return bindings
	}
	selected := make(map[string]string, len(outputs))
	for _, raw := range outputs {
		output, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := output["name"].(string)
		typ, _ := output["type"].(string)
		kind := ""
		switch strings.ToUpper(typ) {
		case "NODE":
			kind = "NODE"
		case "RELATIONSHIP":
			kind = "RELATIONSHIP"
		}
		if name != "" && kind != "" {
			selected[name] = kind
		}
	}
	if clause.YieldStar {
		for name, kind := range selected {
			bindings[name] = privilegeRequirement{EntityKind: kind, Element: "*"}
		}
		return bindings
	}
	for _, yielded := range clause.Yields {
		kind, ok := selected[yielded.Col]
		if !ok {
			continue
		}
		name := yielded.Alias
		if name == "" {
			name = yielded.Col
		}
		bindings[name] = privilegeRequirement{EntityKind: kind, Element: "*"}
	}
	return bindings
}

// cypher25EntityAliasBindings preserves graph selectors through the entity
// aliases introduced by LET and FOR. Unknown or heterogeneous FOR inputs
// intentionally stay fail-closed as ELEMENT *.
func cypher25EntityAliasBindings(clause cypher.Clause, variables, entityLists map[string]privilegeRequirement) map[string]privilegeRequirement {
	bindings := make(map[string]privilegeRequirement)
	switch value := clause.(type) {
	case cypher.LetClause:
		for _, item := range value.Items {
			if item.Alias == "" {
				continue
			}
			if selector, found := cypher25EntityExpressionSelector(item.Expr, variables, entityLists); found {
				bindings[item.Alias] = selector
			}
		}
	case cypher.WithClause:
		if value.Star {
			for name, selector := range variables {
				bindings[name] = selector
			}
		}
		for _, item := range value.Items {
			name := item.Alias
			if variable, ok := item.Expr.(cypher.VarExpr); name == "" && ok {
				name = variable.Name
			}
			if name == "" {
				continue
			}
			if selector, found := cypher25EntityExpressionSelector(item.Expr, variables, entityLists); found {
				bindings[name] = selector
			}
		}
	case cypher.ForClause:
		if value.Var == "" {
			break
		}
		selector, ok := cypher25EntityListElementSelector(value.List, variables, entityLists)
		if !ok {
			break
		}
		bindings[value.Var] = selector
	}
	return bindings
}

// cypher25EntityExpressionSelector preserves provenance only when every
// value-producing branch is known to be an entity. Mixed entity kinds broaden
// to ELEMENT *, while same-kind branches with different labels/types broaden
// to that entity kind's wildcard selector.
func cypher25EntityExpressionSelector(expression cypher.Expr, variables, entityLists map[string]privilegeRequirement) (privilegeRequirement, bool) {
	var selectors []privilegeRequirement
	var unknown bool
	var collect func(cypher.Expr)
	collect = func(value cypher.Expr) {
		if unknown || value == nil {
			return
		}
		if selector, known := cypher25EntityExpressionSelectorLeaf(value, variables, entityLists); known {
			selectors = append(selectors, selector)
			return
		}
		if literal, ok := value.(cypher.LitExpr); ok && literal.Val == nil {
			return
		}
		if selector, known := cypher25EntityExpressionSelector(value, variables, entityLists); known {
			selectors = append(selectors, selector)
			return
		}
		unknown = true
	}
	switch value := expression.(type) {
	case cypher.CallExpr:
		if strings.EqualFold(value.Name, "coalesce") && len(value.Args) > 0 {
			for _, arg := range value.Args {
				collect(arg)
			}
		} else if (strings.EqualFold(value.Name, "head") || strings.EqualFold(value.Name, "last")) && len(value.Args) == 1 {
			if selector, known := cypher25EntityListElementSelector(value.Args[0], variables, entityLists); known {
				selectors = append(selectors, selector)
			} else {
				unknown = true
			}
		}
	case cypher.IndexExpr:
		if selector, known := cypher25EntityListElementSelector(value.Target, variables, entityLists); known {
			selectors = append(selectors, selector)
		} else {
			unknown = true
		}
	case cypher.CaseExpr:
		for _, branch := range value.Whens {
			collect(branch.Then)
		}
		collect(value.Else)
	default:
		return cypher25EntityExpressionSelectorLeaf(expression, variables, entityLists)
	}
	if unknown || len(selectors) == 0 {
		return privilegeRequirement{}, false
	}
	return cypher25MergeEntitySelectors(selectors)
}

func cypher25MergeEntitySelectors(selectors []privilegeRequirement) (privilegeRequirement, bool) {
	if len(selectors) == 0 {
		return privilegeRequirement{}, false
	}
	selector := selectors[0]
	for _, candidate := range selectors[1:] {
		if candidate.EntityKind != selector.EntityKind {
			return privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}, true
		}
		if candidate.Element != selector.Element {
			selector.Element = "*"
		}
	}
	return selector, true
}

func cypher25PathEntityListKey(path, function string) string {
	// Cypher identifiers cannot contain NUL, so these internal bindings cannot
	// collide with user-visible entity-list variables.
	return "\x00path-list:" + function + ":" + path
}

func clearCypher25PathEntityListBindings(entityLists map[string]privilegeRequirement, name string) {
	if name == "" {
		return
	}
	delete(entityLists, cypher25PathEntityListKey(name, "nodes"))
	delete(entityLists, cypher25PathEntityListKey(name, "relationships"))
}

func cypher25PathEntityListSelectors(pattern cypher.Pattern, params cypher.Params) (privilegeRequirement, privilegeRequirement) {
	var nodes, relationships []privilegeRequirement
	var visit func(cypher.Pattern)
	visit = func(current cypher.Pattern) {
		if current.Prefix != nil {
			visit(*current.Prefix)
		}
		if current.Quantified != nil {
			visit(current.Quantified.Pattern)
		}
		for _, element := range current.Elements {
			switch value := element.(type) {
			case cypher.NodeElem:
				labels := append([]string(nil), value.Labels...)
				if len(labels) == 0 && value.LabelExpr != nil {
					labels = labelExprNames(value.LabelExpr)
				}
				dynamic := append([]cypher.Expr(nil), value.DynamicLabels...)
				dynamic = append(dynamic, labelExprDynamicExpressions(value.LabelExpr)...)
				if len(dynamic) > 0 {
					if value.LabelExpr != nil && value.LabelExpr.Op != "dynamic" {
						labels = []string{"*"}
					} else if names, known := resolveDynamicPrivilegeTokens(dynamic, params); known {
						labels = append(labels, names...)
					} else {
						labels = []string{"*"}
					}
				}
				if len(labels) == 0 {
					labels = []string{"*"}
				}
				for _, label := range labels {
					nodes = append(nodes, privilegeRequirement{EntityKind: "NODE", Element: label})
				}
			case cypher.RelElem:
				types := append([]string(nil), value.Types...)
				if len(value.DynamicTypes) > 0 {
					if names, known := resolveDynamicPrivilegeTokens(value.DynamicTypes, params); known {
						types = append(types, names...)
					} else {
						types = []string{"*"}
					}
				}
				if len(types) == 0 {
					types = []string{"*"}
				}
				for _, typ := range types {
					relationships = append(relationships, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: typ})
				}
			}
		}
	}
	visit(pattern)
	nodeSelector, _ := cypher25MergeEntitySelectors(nodes)
	relationshipSelector, _ := cypher25MergeEntitySelectors(relationships)
	return nodeSelector, relationshipSelector
}

func cypher25EntityExpressionSelectorLeaf(expression cypher.Expr, variables, entityLists map[string]privilegeRequirement) (privilegeRequirement, bool) {
	if variable, ok := expression.(cypher.VarExpr); ok {
		selector, found := variables[variable.Name]
		return selector, found && selector.EntityKind != "" && selector.Element != ""
	}
	return privilegeRequirement{}, false
}

func cypher25EntityListBindings(clause cypher.Clause, variables, entityLists map[string]privilegeRequirement) map[string]privilegeRequirement {
	bindings := make(map[string]privilegeRequirement)
	var items []cypher.ReturnItem
	switch value := clause.(type) {
	case cypher.LetClause:
		items = value.Items
	case cypher.WithClause:
		if value.Star {
			for name, selector := range entityLists {
				bindings[name] = selector
			}
		}
		items = value.Items
	case cypher.ReturnClause:
		if value.Star {
			for name, selector := range entityLists {
				bindings[name] = selector
			}
		}
		items = value.Items
	default:
		return bindings
	}
	for _, item := range items {
		name := item.Alias
		if variable, ok := item.Expr.(cypher.VarExpr); name == "" && ok {
			name = variable.Name
		}
		if name == "" {
			continue
		}
		if path, isVariable := item.Expr.(cypher.VarExpr); isVariable {
			aliasedPath := false
			for _, function := range []string{"nodes", "relationships"} {
				if selector, found := entityLists[cypher25PathEntityListKey(path.Name, function)]; found {
					bindings[cypher25PathEntityListKey(name, function)] = selector
					aliasedPath = true
				}
			}
			if aliasedPath {
				continue
			}
		}
		if selector, known := cypher25EntityListElementSelector(item.Expr, variables, entityLists); known {
			bindings[name] = selector
		}
	}
	return bindings
}

func cypher25EntityListElementSelector(expression cypher.Expr, variables, entityLists map[string]privilegeRequirement) (privilegeRequirement, bool) {
	if variable, ok := expression.(cypher.VarExpr); ok {
		selector, found := entityLists[variable.Name]
		return selector, found && selector.EntityKind != "" && selector.Element != ""
	}
	if slice, ok := expression.(cypher.SliceExpr); ok {
		return cypher25EntityListElementSelector(slice.Target, variables, entityLists)
	}
	if call, ok := expression.(cypher.CallExpr); ok && len(call.Args) == 1 {
		switch strings.ToLower(call.Name) {
		case "collect":
			return cypher25EntityExpressionSelector(call.Args[0], variables, entityLists)
		case "tail", "reverse":
			return cypher25EntityListElementSelector(call.Args[0], variables, entityLists)
		case "nodes", "relationships":
			path, isPathVariable := call.Args[0].(cypher.VarExpr)
			if !isPathVariable {
				return privilegeRequirement{}, false
			}
			selector, found := entityLists[cypher25PathEntityListKey(path.Name, strings.ToLower(call.Name))]
			return selector, found && selector.EntityKind != "" && selector.Element != ""
		}
	}
	if comprehension, ok := expression.(cypher.ListCompExpr); ok {
		inputSelector, found := cypher25EntityListElementSelector(comprehension.In, variables, entityLists)
		if !found || comprehension.Var == "" {
			return privilegeRequirement{}, false
		}
		localVariables := make(map[string]privilegeRequirement, len(variables)+1)
		for name, selector := range variables {
			localVariables[name] = selector
		}
		localVariables[comprehension.Var] = inputSelector
		selector, found := cypher25EntityExpressionSelector(comprehension.Result, localVariables, entityLists)
		return selector, found
	}
	if comprehension, ok := expression.(cypher.PatternCompExpr); ok {
		localVariables, localLists, found := cypher25PatternComprehensionBindings(comprehension.Pattern, variables, entityLists)
		if !found {
			return privilegeRequirement{}, false
		}
		selector, found := cypher25EntityExpressionSelector(comprehension.Result, localVariables, localLists)
		return selector, found
	}
	list, ok := expression.(cypher.ListExpr)
	if !ok || len(list.Elems) == 0 {
		return privilegeRequirement{}, false
	}
	selectors := make([]privilegeRequirement, 0, len(list.Elems))
	for _, item := range list.Elems {
		if literal, isLiteral := item.(cypher.LitExpr); isLiteral && literal.Val == nil {
			continue
		}
		current, found := cypher25EntityExpressionSelector(item, variables, entityLists)
		if !found {
			return privilegeRequirement{}, false
		}
		selectors = append(selectors, current)
	}
	return cypher25MergeEntitySelectors(selectors)
}

func cypher25PatternComprehensionBindings(pattern cypher.Pattern, outer, outerLists map[string]privilegeRequirement) (map[string]privilegeRequirement, map[string]privilegeRequirement, bool) {
	variables := make(map[string]privilegeRequirement, len(outer)+len(pattern.Elements))
	for name, selector := range outer {
		variables[name] = selector
	}
	entityLists := make(map[string]privilegeRequirement, len(outerLists)+len(pattern.Elements))
	for name, selector := range outerLists {
		entityLists[name] = selector
	}
	if pattern.PathVar != "" {
		nodes, relationships := cypher25PathEntityListSelectors(pattern, nil)
		if nodes.EntityKind != "" {
			entityLists[cypher25PathEntityListKey(pattern.PathVar, "nodes")] = nodes
		}
		if relationships.EntityKind != "" {
			entityLists[cypher25PathEntityListKey(pattern.PathVar, "relationships")] = relationships
		}
	}
	groupVariables := make(map[string]struct{})
	groupSelectors := make(map[string]privilegeRequirement)
	nestedGroupVariables := make(map[string]struct{})
	var collectNestedGroupVariables func(cypher.Pattern)
	collectNestedGroupVariables = func(current cypher.Pattern) {
		if current.Prefix != nil {
			collectNestedGroupVariables(*current.Prefix)
		}
		if current.Quantified != nil {
			collectPatternElemNames(current.Quantified.Pattern, nestedGroupVariables)
			collectNestedGroupVariables(current.Quantified.Pattern)
		}
	}
	var collectGroupVariables func(cypher.Pattern)
	collectGroupVariables = func(current cypher.Pattern) {
		if current.Prefix != nil {
			collectGroupVariables(*current.Prefix)
		}
		if current.Quantified != nil {
			collectPatternElemNames(current.Quantified.Pattern, groupVariables)
			collectDirectGroupEntitySelectors(current.Quantified.Pattern, groupSelectors)
			collectNestedGroupVariables(current.Quantified.Pattern)
		}
	}
	collectGroupVariables(pattern)
	for name := range groupVariables {
		// Variables introduced by a quantified pattern are group variables
		// (lists), not scalar entities. Removing any outer binding prevents a
		// same-name outer value from lending them an unsound narrow selector.
		delete(variables, name)
	}
	for name, selector := range groupSelectors {
		if _, nested := nestedGroupVariables[name]; nested {
			continue // A nested QPP yields nested lists, so head/last is not scalar.
		}
		entityLists[name] = selector
	}
	var bindFixedPattern func(cypher.Pattern)
	bindFixedPattern = func(current cypher.Pattern) {
		if current.Prefix != nil {
			bindFixedPattern(*current.Prefix)
		}
		if current.Quantified != nil {
			// Its group members are deliberately not scalar bindings.
			bindFixedPattern(current.Quantified.Pattern)
		}
		for _, element := range current.Elements {
			var name string
			var selector privilegeRequirement
			switch value := element.(type) {
			case cypher.NodeElem:
				name = value.Var
				selector = privilegeRequirement{EntityKind: "NODE", Element: "*"}
				if value.LabelExpr == nil && len(value.DynamicLabels) == 0 && len(value.Labels) == 1 {
					selector.Element = value.Labels[0]
				}
			case cypher.RelElem:
				name = value.Var
				selector = privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"}
				if len(value.DynamicTypes) == 0 && len(value.Types) == 1 && !value.VarLength {
					selector.Element = value.Types[0]
				}
			}
			if name == "" {
				continue
			}
			if _, isGroup := groupVariables[name]; isGroup {
				continue
			}
			if existing, found := variables[name]; found {
				selector, _ = cypher25MergeEntitySelectors([]privilegeRequirement{existing, selector})
			}
			variables[name] = selector
		}
	}
	bindFixedPattern(pattern)
	return variables, entityLists, true
}

func collectDirectGroupEntitySelectors(pattern cypher.Pattern, selectors map[string]privilegeRequirement) {
	if pattern.Prefix != nil {
		collectDirectGroupEntitySelectors(*pattern.Prefix, selectors)
	}
	for _, element := range pattern.Elements {
		var name string
		var selector privilegeRequirement
		switch value := element.(type) {
		case cypher.NodeElem:
			name = value.Var
			selector = privilegeRequirement{EntityKind: "NODE", Element: "*"}
			if value.LabelExpr == nil && len(value.DynamicLabels) == 0 && len(value.Labels) == 1 {
				selector.Element = value.Labels[0]
			}
		case cypher.RelElem:
			name = value.Var
			selector = privilegeRequirement{EntityKind: "RELATIONSHIP", Element: "*"}
			if len(value.DynamicTypes) == 0 && len(value.Types) == 1 && !value.VarLength {
				selector.Element = value.Types[0]
			}
		}
		if name == "" {
			continue
		}
		if existing, found := selectors[name]; found {
			selector, _ = cypher25MergeEntitySelectors([]privilegeRequirement{existing, selector})
		}
		selectors[name] = selector
	}
}

func collectPatternElemNames(pattern cypher.Pattern, names map[string]struct{}) {
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case cypher.NodeElem:
			if value.Var != "" {
				names[value.Var] = struct{}{}
			}
		case cypher.RelElem:
			if value.Var != "" {
				names[value.Var] = struct{}{}
			}
		}
	}
	if pattern.Prefix != nil {
		collectPatternElemNames(*pattern.Prefix, names)
	}
	if pattern.Quantified != nil {
		collectPatternElemNames(pattern.Quantified.Pattern, names)
	}
}

// queryOutputEntitySelectors records entity provenance for the columns a query
// exports. It is used at sequential query boundaries, where an entity alias
// may originate from any UNION arm and still needs the matching property READ
// privilege in the following query part.
func queryOutputEntitySelectors(query *cypher.Query, params cypher.Params) map[string][]privilegeRequirement {
	if query == nil {
		return nil
	}
	var left map[string][]privilegeRequirement
	if query.UnionLeft != nil {
		left = queryOutputEntitySelectors(query.UnionLeft, params)
	} else {
		left = clauseOutputEntitySelectors(query.Clauses, params)
	}
	if query.Union == nil {
		return left
	}
	right := queryOutputEntitySelectors(query.Union, params)
	merged := make(map[string][]privilegeRequirement, len(left)+len(right))
	for name, selectors := range left {
		merged[name] = append([]privilegeRequirement(nil), selectors...)
	}
	for name, selectors := range right {
		for _, selector := range selectors {
			found := false
			for _, existing := range merged[name] {
				if existing == selector {
					found = true
					break
				}
			}
			if !found {
				merged[name] = append(merged[name], selector)
			}
		}
	}
	return merged
}

func clauseOutputEntitySelectors(clauses []cypher.Clause, params cypher.Params) map[string][]privilegeRequirement {
	variables := map[string][]privilegeRequirement{}
	output := map[string][]privilegeRequirement(nil)
	var addPattern func(cypher.Pattern)
	addPattern = func(pattern cypher.Pattern) {
		if pattern.Quantified != nil {
			addPattern(pattern.Quantified.Pattern)
		}
		for _, element := range pattern.Elements {
			var name string
			var selectors []privilegeRequirement
			switch value := element.(type) {
			case cypher.NodeElem:
				name = value.Var
				labels := value.Labels
				if len(labels) == 0 && value.LabelExpr != nil {
					labels = labelExprAlternatives(value.LabelExpr)
				}
				dynamic := append([]cypher.Expr(nil), value.DynamicLabels...)
				if value.LabelExpr != nil && value.LabelExpr.Op == "dynamic" {
					dynamic = append(dynamic, value.LabelExpr.Dynamic)
				}
				if names, known := resolveDynamicPrivilegeTokens(dynamic, params); known {
					labels = append(labels, names...)
				} else if len(dynamic) > 0 {
					labels = []string{"*"}
				}
				if len(labels) == 0 {
					labels = []string{"*"}
				}
				for _, label := range labels {
					selectors = append(selectors, privilegeRequirement{EntityKind: "NODE", Element: label})
				}
			case cypher.RelElem:
				name = value.Var
				types := append([]string(nil), value.Types...)
				if names, known := resolveDynamicPrivilegeTokens(value.DynamicTypes, params); known {
					types = append(types, names...)
				} else if len(value.DynamicTypes) > 0 {
					types = []string{"*"}
				}
				if len(types) == 0 {
					types = []string{"*"}
				}
				for _, typ := range types {
					selectors = append(selectors, privilegeRequirement{EntityKind: "RELATIONSHIP", Element: typ})
				}
			}
			if name != "" && len(selectors) > 0 {
				variables[name] = selectors
			}
		}
	}
	project := func(projection cypher.Projection) map[string][]privilegeRequirement {
		projected := make(map[string][]privilegeRequirement)
		if projection.Star {
			for name, selectors := range variables {
				projected[name] = append([]privilegeRequirement(nil), selectors...)
			}
		}
		for _, item := range projection.Items {
			variable, ok := item.Expr.(cypher.VarExpr)
			if !ok {
				continue
			}
			name := item.Alias
			if name == "" {
				name = variable.Name
			}
			projected[name] = append([]privilegeRequirement(nil), variables[variable.Name]...)
			if len(projected[name]) == 0 {
				projected[name] = []privilegeRequirement{{EntityKind: "ELEMENT", Element: "*"}}
			}
		}
		return projected
	}
	for _, clause := range clauses {
		switch value := clause.(type) {
		case cypher.MatchClause:
			for _, pattern := range value.Patterns {
				addPattern(pattern)
			}
		case cypher.CreateClause:
			for _, pattern := range value.Patterns {
				addPattern(pattern)
			}
		case cypher.MergeClause:
			addPattern(value.Pattern)
		case cypher.LetClause:
			for _, item := range value.Items {
				variable, ok := item.Expr.(cypher.VarExpr)
				if !ok {
					continue
				}
				name := item.Alias
				if name == "" {
					name = variable.Name
				}
				if selectors, found := variables[variable.Name]; found {
					variables[name] = append([]privilegeRequirement(nil), selectors...)
				}
			}
		case cypher.WithClause:
			output = project(value.Projection)
			variables = output
		case cypher.ReturnClause:
			output = project(value.Projection)
		case cypher.NextClause:
			variables = output
			output = nil
		}
	}
	if output != nil {
		return output
	}
	return variables
}

func resolveDynamicPrivilegeTokens(expressions []cypher.Expr, params cypher.Params) ([]string, bool) {
	var tokens []string
	for _, expression := range expressions {
		value, constant, err := cypher.EvaluateConstantExpression(expression, params)
		if !constant || err != nil {
			return nil, false
		}
		appendToken := func(token string) bool {
			if token == "" {
				return false
			}
			for _, old := range tokens {
				if strings.EqualFold(old, token) {
					return true
				}
			}
			tokens = append(tokens, token)
			return true
		}
		switch token := value.(type) {
		case string:
			if !appendToken(token) {
				return nil, false
			}
		case []string:
			for _, item := range token {
				if !appendToken(item) {
					return nil, false
				}
			}
		case []any:
			for _, item := range token {
				name, ok := item.(string)
				if !ok || !appendToken(name) {
					return nil, false
				}
			}
		default:
			return nil, false
		}
	}
	return tokens, true
}

func resolveDynamicPropertyName(expression cypher.Expr, params cypher.Params) (string, bool) {
	if expression == nil {
		return "", false
	}
	value, constant, err := cypher.EvaluateConstantExpression(expression, params)
	if err != nil || !constant {
		return "", false
	}
	name, ok := value.(string)
	return name, ok && name != ""
}

func labelExprNames(expr *cypher.LabelExpr) []string {
	if expr == nil {
		return nil
	}
	var names []string
	if expr.Op == "name" {
		names = append(names, expr.Name)
	}
	names = append(names, labelExprNames(expr.Left)...)
	names = append(names, labelExprNames(expr.Right)...)
	return names
}

// labelExprAlternatives returns labels such that every node that matches the
// expression has at least one of them. The result is "*" if there are none, and
// empty for a dynamic label, which has its own analysis.
func labelExprAlternatives(expr *cypher.LabelExpr) []string {
	if expr == nil {
		return nil
	}
	switch expr.Op {
	case "name":
		return []string{expr.Name}
	case "dynamic":
		return nil
	case "and":
		for _, side := range []*cypher.LabelExpr{expr.Left, expr.Right} {
			if labels := labelExprAlternatives(side); len(labels) != 0 && !slices.Contains(labels, "*") {
				return labels
			}
		}
	case "or":
		left, right := labelExprAlternatives(expr.Left), labelExprAlternatives(expr.Right)
		if len(left) == 0 || len(right) == 0 || slices.Contains(left, "*") || slices.Contains(right, "*") {
			break
		}
		labels := slices.Clone(left)
		for _, label := range right {
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		return labels
	}
	return []string{"*"}
}

// subqueryImports returns the entries of the outer variables that a CALL
// subquery can see.
func subqueryImports[T any](subquery cypher.SubqueryClause, outer map[string]T) map[string]T {
	inner := map[string]T{}
	switch {
	case subquery.Scope != nil:
		for _, name := range subquery.Scope {
			for _, key := range []string{name, cypher25PathEntityListKey(name, "nodes"), cypher25PathEntityListKey(name, "relationships")} {
				if value, found := outer[key]; found {
					inner[key] = value
				}
			}
		}
	case subquery.HasScopeClause:
		maps.Copy(inner, outer)
	case len(subquery.Clauses) > 0:
		// Without a scope clause, only a WITH at the start imports variables.
		if _, imports := subquery.Clauses[0].(cypher.WithClause); imports {
			maps.Copy(inner, outer)
		}
	}
	return inner
}

// subqueryExports analyses the clauses of a CALL subquery and returns the
// variables that its RETURN adds to the outer scope.
func subqueryExports(list []cypher.Clause, analyse func([]cypher.Clause) map[string]privilegeRequirement) map[string]privilegeRequirement {
	inner := analyse(list)
	exported := map[string]privilegeRequirement{}
	if len(list) == 0 {
		return exported
	}
	returned, ok := list[len(list)-1].(cypher.ReturnClause)
	if !ok {
		return exported
	}
	if returned.Star {
		maps.Copy(exported, inner)
	}
	for _, item := range returned.Items {
		variable, direct := item.Expr.(cypher.VarExpr)
		if !direct {
			continue
		}
		name := item.Alias
		if name == "" {
			name = variable.Name
		}
		if selector, found := inner[variable.Name]; found {
			exported[name] = selector
		}
	}
	return exported
}

// commonSelectors returns selectors for the columns of a UNION that cover the
// elements of both parts.
func commonSelectors(left, right map[string]privilegeRequirement) map[string]privilegeRequirement {
	common := map[string]privilegeRequirement{}
	for name, selector := range left {
		other, found := right[name]
		switch {
		case !found:
			// The column of the other part is not a variable, so the element is
			// unknown.
			continue
		case other.EntityKind != selector.EntityKind:
			selector = privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}
		case other.Element != selector.Element:
			selector = privilegeRequirement{EntityKind: selector.EntityKind, Element: "*"}
		}
		common[name] = selector
	}
	return common
}

func labelExprDynamicExpressions(expr *cypher.LabelExpr) []cypher.Expr {
	if expr == nil {
		return nil
	}
	if expr.Op == "dynamic" {
		return []cypher.Expr{expr.Dynamic}
	}
	values := append(labelExprDynamicExpressions(expr.Left), labelExprDynamicExpressions(expr.Right)...)
	return values
}

func selectorForExpr(expr cypher.Expr, variables map[string]privilegeRequirement) privilegeRequirement {
	if prop, ok := expr.(cypher.PropExpr); ok {
		expr = prop.Target
	}
	if variable, ok := expr.(cypher.VarExpr); ok {
		if selector, found := variables[variable.Name]; found {
			return selector
		}
	}
	return privilegeRequirement{EntityKind: "ELEMENT", Element: "*"}
}

func (s *Server) rolePrivilegeFlagsFor(roles []string, graphName string, requirement privilegeRequirement) (bool, bool) {
	return s.rolePrivilegeFlagsForUser(roles, "", graphName, requirement)
}

// applyBoltImpersonation applies the per-transaction Bolt imp_user selector.
// The authenticated identity remains separate so a delegated user cannot
// inherit the caller's privileges or use a delegated context to authorize a
// second impersonation.
func (s *Server) applyBoltImpersonation(cs *connState, metadata any) (func(), error) {
	values, ok := metadata.(map[string]any)
	if !ok {
		return nil, nil
	}
	rawTarget, present := values["imp_user"]
	if !present || rawTarget == nil {
		return nil, nil
	}
	target, ok := rawTarget.(string)
	if !ok || strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("Bolt imp_user must be a non-empty username")
	}
	target = normalizeAdminUser(target)
	if cs.impersonatedUser != "" {
		if strings.EqualFold(cs.impersonatedUser, target) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot change impersonated user within a Bolt transaction")
	}
	principal := cs.authPrincipal
	roles := append([]string(nil), cs.authRoles...)
	if principal == "" {
		principal = cs.principal
		roles = append(roles[:0], cs.roles...)
	}
	if principal == "" || !s.authEnabled() {
		return nil, fmt.Errorf("Bolt impersonation requires an authenticated principal")
	}
	// Refresh the authenticated principal's role set before checking the
	// delegation grant so revocations take effect on an already-open session.
	if authenticated, exists := s.lookupUser(principal); exists {
		roles = append(roles[:0], authenticated.Roles...)
		cs.authRoles = append(cs.authRoles[:0], authenticated.Roles...)
	}
	if strings.EqualFold(principal, target) {
		cs.principal = principal
		cs.roles = roles
		return func() {}, nil
	}
	user, exists := s.lookupUser(target)
	if !exists || user.Suspended {
		return nil, fmt.Errorf("user %q does not exist or cannot be impersonated", target)
	}
	granted, denied := s.rolePrivilegeFlagsForUser(roles, principal, "", privilegeRequirement{
		Scope: "DBMS", Action: "IMPERSONATE", Element: target,
	})
	if denied || !granted {
		return nil, fmt.Errorf("principal %q is not authorized to impersonate user %q", principal, target)
	}
	cs.authPrincipal = principal
	cs.authRoles = append(cs.authRoles[:0], roles...)
	cs.impersonatedUser = target
	cs.principal = target
	cs.roles = append(cs.roles[:0], user.Roles...)
	return func() {
		s.clearBoltImpersonation(cs)
		s.updateConnection(cs)
	}, nil
}

func (s *Server) clearBoltImpersonation(cs *connState) {
	if cs == nil || cs.impersonatedUser == "" {
		return
	}
	cs.impersonatedUser = ""
	cs.principal = cs.authPrincipal
	cs.roles = append(cs.roles[:0], cs.authRoles...)
}

func (s *Server) rolePrivilegeFlagsForUser(roles []string, principal, graphName string, requirement privilegeRequirement) (bool, bool) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(principal)]; ok && user.HomeDatabase != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
		graphName = s.manager.CanonicalName(graphName)
	}
	var granted, denied bool
	effectiveRoles := append([]string(nil), roles...)
	publicIncluded := false
	for _, role := range effectiveRoles {
		if strings.EqualFold(role, "public") {
			publicIncluded = true
			break
		}
	}
	if !publicIncluded {
		effectiveRoles = append(effectiveRoles, "public")
	}
	for _, role := range effectiveRoles {
		privileges, configured := s.rolePrivileges[strings.ToLower(role)]
		if strings.EqualFold(role, "public") && !configured {
			privileges = defaultPublicPrivileges()
		} else if builtinRole(role) {
			privileges = append(builtinRolePrivileges(role), privileges...)
		}
		for _, privilege := range privileges {
			scope := requirement.Scope
			if scope == "" {
				scope = "GRAPH"
			}
			if privilege.Scope != scope || (scope != "DBMS" && !privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph)) {
				continue
			}
			if !privilegeActionCoversForRequirement(privilege.Action, requirement) || !privilegeEntityCovers(privilege, requirement) {
				continue
			}
			if strings.EqualFold(requirement.Action, "IMPERSONATE") && len(privilege.Users) > 0 && !nameListCovers(privilege.Users, requirement.Element) {
				continue
			}
			if privilege.Effect == "DENY" {
				// A pattern predicate denies matching entities at execution time;
				// it must not reject the whole query before candidates are known.
				// Entity-scoped TRAVERSE denials have the same row-filtering
				// semantics even when expressed with NODES/RELATIONSHIPS rather
				// than a pattern predicate. The entity access filter applies the
				// denial to matching candidates after the query is planned.
				entityScopedTraversal := requirement.Scope == "GRAPH" &&
					strings.EqualFold(privilege.Action, "TRAVERSE") && len(privilege.Elements) > 0 &&
					!nameListCovers(privilege.Elements, "*")
				if !privilege.hasScopedGraphSelector() && !entityScopedTraversal {
					denied = true
				}
			} else if privilege.Effect == "GRANT" {
				granted = true
			}
		}
	}
	return granted, denied
}

func privilegeGraphCovers(selector, graphName string) bool {
	return privilegeGraphCoversForHome(selector, graphName, "gql")
}

func privilegeGraphCoversForHome(selector, graphName, homeGraph string) bool {
	if strings.EqualFold(strings.TrimSpace(selector), "HOME") {
		return strings.EqualFold(strings.TrimSpace(graphName), strings.TrimSpace(homeGraph))
	}
	return nameListCovers(splitPrivilegeNames(selector), graphName)
}

func (privilege Privilege) hasScopedGraphSelector() bool {
	return privilege.Predicate != "" || privilege.PatternProperties != "" || privilege.PathPattern != "" ||
		privilege.StartVariable != "" || privilege.EndVariable != "" ||
		len(privilege.StartLabels) > 0 || len(privilege.EndLabels) > 0 || privilege.PatternDirection != ""
}

func privilegeActionCoversForRequirement(granted string, requirement privilegeRequirement) bool {
	if granted == "DATABASE MANAGEMENT" {
		switch requirement.Action {
		case "CREATE ALIAS", "ALTER ALIAS", "DROP ALIAS":
			return !requirement.localAliasManagementOnly
		}
	}
	return privilegeActionCovers(granted, requirement.Action)
}

func privilegeActionCovers(granted, required string) bool {
	if granted == "CREATE NEW NAME" && required == "CREATE NEW PROPERTY NAME" {
		return true
	}
	if granted == "SHOW SERVER" {
		granted = "SHOW SERVERS"
	}
	if required == "SHOW SERVER" {
		required = "SHOW SERVERS"
	}
	if granted == required {
		return true
	}
	if granted == "ALL GRAPH PRIVILEGES" && isGraphPrivilegeAction(required) {
		return true
	}
	if granted == "ALL DBMS PRIVILEGES" && isDBMSPrivilegeAction(required) {
		return true
	}
	for _, prefix := range []string{
		"EXECUTE PROCEDURE ", "EXECUTE BOOSTED PROCEDURE ",
		"EXECUTE USER DEFINED FUNCTION ", "EXECUTE BOOSTED USER DEFINED FUNCTION ",
	} {
		if strings.HasPrefix(granted, prefix) && strings.HasPrefix(required, prefix) {
			for _, pattern := range splitPrivilegeNames(strings.TrimSpace(strings.TrimPrefix(granted, prefix))) {
				if globPrivilegeNameMatches(pattern, strings.TrimSpace(strings.TrimPrefix(required, prefix))) {
					return true
				}
			}
		}
	}
	if granted == "ALL DATABASE PRIVILEGES" {
		switch required {
		case "ACCESS", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "INDEX MANAGEMENT",
			"CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT", "CONSTRAINT MANAGEMENT",
			"NAME MANAGEMENT", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "CREATE NEW PROPERTY NAME":
			return true
		default:
			return false
		}
	}
	if granted == "TRANSACTION MANAGEMENT" && (required == "SHOW TRANSACTION" || required == "TERMINATE TRANSACTION") {
		return true
	}
	if granted == "INDEX MANAGEMENT" && (required == "CREATE INDEX" || required == "DROP INDEX" || required == "SHOW INDEX") {
		return true
	}
	if granted == "CONSTRAINT MANAGEMENT" && (required == "CREATE CONSTRAINT" || required == "DROP CONSTRAINT" || required == "SHOW CONSTRAINT") {
		return true
	}
	if granted == "NAME MANAGEMENT" && (required == "CREATE NEW LABEL" || required == "CREATE NEW TYPE" || required == "CREATE NEW NAME" || required == "CREATE NEW PROPERTY NAME") {
		return true
	}
	// MERGE is a compound graph privilege: it includes matching (traversal
	// and property reads), creation, and setting properties. Keep this
	// implication here so the ordinary per-action authorization path applies
	// the same graph/entity/property scopes to inherited permissions.
	if granted == "MERGE" && (required == "MATCH" || required == "TRAVERSE" || required == "READ" || required == "CREATE" || required == "SET PROPERTY" || required == "REMOVE PROPERTY") {
		return true
	}
	// Neo4j's SET PROPERTY privilege covers property removal as well as
	// assignment: REMOVE has no separate core graph privilege there. Keep the
	// local REMOVE PROPERTY action as a narrower accepted extension, while
	// honoring the standard SET PROPERTY grant/deny for REMOVE clauses.
	if propertyActionCovers(granted, required) {
		return true
	}
	if granted == "DATABASE MANAGEMENT" && (required == "CREATE DATABASE" || required == "DROP DATABASE" || required == "ALTER DATABASE" || required == "SET DATABASE ACCESS" || required == "SET DATABASE DEFAULT LANGUAGE" || required == "ALTER COMPOSITE DATABASE" || required == "CREATE COMPOSITE DATABASE" || required == "DROP COMPOSITE DATABASE" || required == "SHOW DATABASE") {
		return true
	}
	if granted == "ALIAS MANAGEMENT" && (required == "CREATE ALIAS" || required == "ALTER ALIAS" || required == "DROP ALIAS" || required == "SHOW ALIAS") {
		return true
	}
	if granted == "COMPOSITE DATABASE MANAGEMENT" && (required == "CREATE COMPOSITE DATABASE" || required == "DROP COMPOSITE DATABASE" || required == "ALTER COMPOSITE DATABASE") {
		return true
	}
	if granted == "SERVER MANAGEMENT" && (required == "CREATE SERVER" || required == "ENABLE SERVER" || required == "ALTER SERVER" || required == "DROP SERVER" || required == "RENAME SERVER" || required == "SHOW SERVERS" || required == "REALLOCATE DATABASE" || required == "DEALLOCATE DATABASE") {
		return true
	}
	if granted == "ALTER USER" && (required == "SET PASSWORDS" || required == "SET AUTH" || required == "SET USER STATUS" || required == "SET USER HOME DATABASE") {
		return true
	}
	if granted == "USER MANAGEMENT" && (required == "CREATE USER" || required == "ALTER USER" || required == "RENAME USER" || required == "DROP USER" || required == "SHOW USER" || required == "SHOW USER CREDENTIALS" || required == "SET PASSWORDS" || required == "SET AUTH" || required == "SET USER STATUS" || required == "SET USER HOME DATABASE") {
		return true
	}
	if granted == "ROLE MANAGEMENT" && (required == "CREATE ROLE" || required == "DROP ROLE" || required == "RENAME ROLE" || required == "ASSIGN ROLE" || required == "REMOVE ROLE" || required == "SHOW ROLE") {
		return true
	}
	if granted == "PRIVILEGE MANAGEMENT" && (required == "ASSIGN PRIVILEGE" || required == "REMOVE PRIVILEGE" || required == "SHOW PRIVILEGE") {
		return true
	}
	if granted == "AUTH RULE MANAGEMENT" && (required == "CREATE AUTH RULE" || required == "ALTER AUTH RULE" || required == "DROP AUTH RULE" || required == "RENAME AUTH RULE" || required == "SHOW AUTH RULE") {
		return true
	}
	if granted == "USER METADATA MANAGEMENT" && (required == "SET USER METADATA" || required == "SHOW USER METADATA") {
		return true
	}
	if granted == "SECRETS MANAGEMENT" && (required == "READ SECRETS" || required == "SHOW SECRETS" || required == "WRITE SECRETS") {
		return true
	}
	if granted == "WRITE" && isGraphPrivilegeAction(required) &&
		(required == "CREATE" || required == "DELETE" || required == "MERGE" || required == "SET PROPERTY" ||
			required == "REMOVE PROPERTY" || required == "SET LABEL" || required == "REMOVE LABEL") {
		return true
	}
	return granted == "MATCH" && (required == "READ" || required == "TRAVERSE")
}

func isGraphPrivilegeAction(action string) bool {
	switch action {
	case "TRAVERSE", "READ", "MATCH", "CREATE", "DELETE", "MERGE", "SET PROPERTY", "REMOVE PROPERTY",
		"SET LABEL", "REMOVE LABEL", "WRITE":
		return true
	default:
		return false
	}
}

func isDBMSPrivilegeAction(action string) bool {
	switch action {
	case "ALIAS MANAGEMENT", "ALL DBMS PRIVILEGES", "ALTER ALIAS", "ALTER AUTH RULE", "ALTER DATABASE",
		"ALTER COMPOSITE DATABASE", "ALTER USER", "ASSIGN PRIVILEGE", "ASSIGN ROLE", "AUTH RULE MANAGEMENT",
		"COMPOSITE DATABASE MANAGEMENT", "CREATE ALIAS", "CREATE AUTH RULE", "CREATE COMPOSITE DATABASE",
		"ALTER SERVER", "CREATE DATABASE", "CREATE ROLE", "CREATE SERVER", "CREATE USER", "DATABASE MANAGEMENT", "DEALLOCATE DATABASE",
		"DROP ALIAS", "DROP AUTH RULE", "DROP COMPOSITE DATABASE", "DROP DATABASE", "DROP ROLE", "DROP SERVER",
		"DROP USER", "ENABLE SERVER", "EXECUTE ADMIN PROCEDURES", "IMPERSONATE", "PRIVILEGE MANAGEMENT",
		"READ SECRETS", "REALLOCATE DATABASE", "RENAME AUTH RULE", "RENAME ROLE", "RENAME SERVER", "RENAME USER",
		"REMOVE PRIVILEGE", "REMOVE ROLE", "ROLE MANAGEMENT", "SECRETS MANAGEMENT", "SERVER MANAGEMENT", "SET AUTH",
		"SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "SET PASSWORDS", "SET USER HOME DATABASE", "SET USER METADATA",
		"SET USER STATUS", "SHOW ALIAS", "SHOW AUTH RULE", "SHOW DATABASE", "SHOW PRIVILEGE", "SHOW ROLE", "SHOW SECRETS", "SHOW SERVERS",
		"SHOW SETTING", "SHOW USER", "SHOW USER CREDENTIALS", "SHOW USER METADATA", "USER MANAGEMENT", "USER METADATA MANAGEMENT",
		"WRITE SECRETS":
		return true
	default:
		for _, prefix := range []string{
			"EXECUTE PROCEDURE ", "EXECUTE BOOSTED PROCEDURE ",
			"EXECUTE USER DEFINED FUNCTION ", "EXECUTE BOOSTED USER DEFINED FUNCTION ",
		} {
			if strings.HasPrefix(action, prefix) && strings.TrimSpace(strings.TrimPrefix(action, prefix)) != "" {
				return true
			}
		}
		return false
	}
}

func propertyActionCovers(granted, required string) bool {
	return granted == "SET PROPERTY" && required == "REMOVE PROPERTY"
}

func globPrivilegeNameMatches(pattern, name string) bool {
	quoted := regexp.QuoteMeta(pattern)
	quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
	quoted = strings.ReplaceAll(quoted, `\?`, `.`)
	matched, _ := regexp.MatchString("(?i)^"+quoted+"$", name)
	return matched
}

func privilegeEntityCovers(privilege Privilege, requirement privilegeRequirement) bool {
	if requirement.Action == "READ SECRETS" {
		if privilege.Action == "SECRETS MANAGEMENT" {
			return true
		}
		return elementNameListCovers(privilege.Properties, requirement.Element)
	}
	if requirement.Action == "SHOW SETTING" {
		if requirement.Element == "" || len(privilege.Elements) == 0 {
			return true
		}
		for _, pattern := range privilege.Elements {
			if globPrivilegeNameMatches(pattern, requirement.Element) {
				return true
			}
		}
		return false
	}
	if requirement.Action == "SET LABEL" || requirement.Action == "REMOVE LABEL" {
		if privilege.EntityKind != "" && privilege.EntityKind != "ELEMENT" && !strings.EqualFold(privilege.EntityKind, requirement.EntityKind) {
			return false
		}
		if len(privilege.Properties) > 0 {
			if !elementNameListCovers(privilege.Properties, requirement.Element) {
				return false
			}
			return len(privilege.Elements) == 0 || elementNameListCovers(privilege.Elements, requirement.TargetElement)
		}
		// Preserve the earlier local syntax where the entity selector doubled
		// as the label selector (e.g. SET LABEL ON GRAPH g NODES NewLabel).
		return len(privilege.Elements) == 0 || elementNameListCovers(privilege.Elements, requirement.Element)
	}
	if privilege.EntityKind != "" && privilege.EntityKind != "ELEMENT" && !strings.EqualFold(privilege.EntityKind, requirement.EntityKind) {
		return false
	}
	if len(privilege.Elements) > 0 {
		if !elementNameListCovers(privilege.Elements, requirement.Element) {
			return false
		}
	}
	if requirement.Property != "" && len(privilege.Properties) > 0 && !elementNameListCovers(privilege.Properties, requirement.Property) {
		return false
	}
	return true
}

func nameListCovers(names []string, value string) bool {
	if value == "*" {
		return len(names) == 1 && names[0] == "*"
	}
	for _, name := range names {
		if name == "*" || strings.EqualFold(name, value) {
			return true
		}
	}
	return false
}

// Graph element selectors name case-sensitive Cypher labels, relationship
// types, and property keys. Keep this separate from case-insensitive database,
// user, and role name matching in nameListCovers.
func elementNameListCovers(names []string, value string) bool {
	if value == "*" {
		return len(names) == 1 && names[0] == "*"
	}
	for _, name := range names {
		if name == "*" || name == value {
			return true
		}
	}
	return false
}

func (s *Server) authorizeEditorTokens(cs *connState, q *cypher.Query, source string, params cypher.Params) error {
	if s.manager != nil {
		selected := cs.database
		if useName, hasUse, err := cypher.ResolveUseDatabase(q, params); err == nil && hasUse {
			selected = useName
		}
		if s.manager.IsRemoteAlias(selected) {
			return nil // The remote DBMS performs its own schema-token authorization.
		}
	}
	d, err := s.selectedDB(cs)
	if useName, selected, resolveErr := cypher.ResolveUseDatabase(q, params); resolveErr == nil && selected {
		if s.manager != nil {
			d, err = s.manager.Get(useName)
		} else if !strings.EqualFold(useName, "gql") {
			return fmt.Errorf("database %q does not exist", useName)
		}
	}
	if err != nil {
		return err
	}
	labels, types, properties := d.SchemaTokens()
	known := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	tokens := cypher.WriteTokens(q)
	if tokens.DynamicLabelOrType || tokens.DynamicPropertyKey || cypher.HasPreflightSafeWriteProcedure(q) {
		if !safeDynamicTokenPreflight(q, source, params) {
			return fmt.Errorf("editor role cannot preflight schema tokens in queries with unsafe procedures, cross-database or transactional subqueries, or unauthorized external sources")
		}
		preflight := d.GraphSnapshot()
		if _, err := cypher.ExecParams(preflight, q, params); err != nil {
			return fmt.Errorf("editor schema-token preflight failed: %w", err)
		}
		createdLabels, createdTypes, createdProperties := graphSchemaTokens(preflight)
		for _, label := range createdLabels {
			if !known(labels, label) {
				return fmt.Errorf("editor role cannot create label %q; publisher role required", label)
			}
		}
		for _, typ := range createdTypes {
			if !known(types, typ) {
				return fmt.Errorf("editor role cannot create relationship type %q; publisher role required", typ)
			}
		}
		for _, property := range createdProperties {
			if !known(properties, property) {
				return fmt.Errorf("editor role cannot create property key %q; publisher role required", property)
			}
		}
	}
	for _, label := range tokens.Labels {
		if !known(labels, label) {
			return fmt.Errorf("editor role cannot create label %q; publisher role required", label)
		}
	}
	for _, typ := range tokens.Types {
		if !known(types, typ) {
			return fmt.Errorf("editor role cannot create relationship type %q; publisher role required", typ)
		}
	}
	for _, property := range tokens.Properties {
		if !known(properties, property) {
			return fmt.Errorf("editor role cannot create property key %q; publisher role required", property)
		}
	}
	return nil
}

func safeDynamicTokenPreflight(query *cypher.Query, source string, params cypher.Params) bool {
	functions, err := cypher.UserDefinedFunctionsCalled(source)
	if err != nil || len(functions) != 0 {
		return false
	}
	if cypher.SafeForAuthorizationPreflight(query) {
		return true
	}
	_, hasAuthorizer := params[cypher.LoadCSVAuthorizerParam].(cypher.LoadCSVAuthorizer)
	_, hasCache := params[cypher.LoadCSVSourceCacheParam].(*cypher.LoadCSVSourceCache)
	return hasAuthorizer && hasCache && cypher.HasLoadCSV(query) && cypher.SafeForAuthorizationPreflightWithLoadCSV(query)
}

func graphSchemaTokens(g *graph.Graph) (labels, types, properties []string) {
	labelSet, typeSet, propertySet := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, node := range g.Nodes() {
		for _, label := range node.Labels {
			labelSet[label] = true
		}
		for property := range node.Props {
			propertySet[property] = true
		}
	}
	for _, rel := range g.Rels() {
		typeSet[rel.Type] = true
		for property := range rel.Props {
			propertySet[property] = true
		}
	}
	for label := range labelSet {
		labels = append(labels, label)
	}
	for typ := range typeSet {
		types = append(types, typ)
	}
	for property := range propertySet {
		properties = append(properties, property)
	}
	sort.Strings(labels)
	sort.Strings(types)
	sort.Strings(properties)
	return labels, types, properties
}

func dynamicTokenParam(expression cypher.Expr, params cypher.Params) (any, bool) {
	variable, ok := expression.(cypher.VarExpr)
	if !ok || params == nil {
		return nil, false
	}
	value, ok := params[variable.Name]
	return value, ok
}

func allKnownSchemaTokens(value any, knownTokens []string) bool {
	known := func(token string) bool {
		for _, candidate := range knownTokens {
			if candidate == token {
				return true
			}
		}
		return false
	}
	check := func(token any) bool {
		name, ok := token.(string)
		return ok && name != "" && known(name)
	}
	switch values := value.(type) {
	case string:
		return check(values)
	case []string:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	case []any:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
