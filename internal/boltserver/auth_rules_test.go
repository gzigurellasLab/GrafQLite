package boltserver

import (
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestAuthRuleConditionValidationFailsClosed(t *testing.T) {
	for _, condition := range []string{
		"'finance' IN abac.oidc.claims()",
		"dbms.security.listUsers() = []",
		"'finance' IN abac.native.user_tags() AND EXISTS { MATCH (n) RETURN n }",
		"'finance' IN abac.native.user_tags() AND unsupported(value)",
		"cardinality([1, 2]) = 2",
		"point({x: 1.0, y: 2.0}) IS NOT NULL",
		"date() IS NOT NULL",
		"datetime() IS NOT NULL",
		"localdatetime() IS NOT NULL",
		"localtime() IS NOT NULL",
		"time() IS NOT NULL",
		"date.statement() IS NOT NULL",
		"datetime.statement() IS NOT NULL",
		"localdatetime.statement() IS NOT NULL",
		"localtime.statement() IS NOT NULL",
		"time.statement() IS NOT NULL",
	} {
		if err := validateAuthRuleCondition(condition); err == nil {
			t.Errorf("unsafe or unsupported condition accepted: %q", condition)
		}
	}
	for _, condition := range []string{
		"'finance' IN abac.native.user_tags()",
		`"unsupported()" = "unsupported()"`,
		`"__unsupported_abac_provider__" = "__unsupported_abac_provider__"`,
		"abac.oidc.user_attribute('department') = 'finance'",
		"abac.oidc.user_attribute(toLower('DEPARTMENT')) = 'finance'",
		"abac.oidc.user_attribute('profile').region IN ['eu', 'us']",
		"any(tag IN abac.native.user_tags() WHERE tag STARTS WITH 'finance')",
		"NOT ('restricted' IN abac.native.user_tags())",
		"'engineering' IN abac.plugin.user_tags() AND 'internal' IN abac.native.user_tags()",
		"true AND (false OR ('a' IN ['a']))",
		"CASE WHEN (true) THEN (true) ELSE (false) END",
		"1 IN ([1]) XOR (false) AND NOT(false)",
		"'finance' IN abac.native.user_tags() AND time.transaction('UTC').hour >= 9 AND time.transaction('UTC').hour < 17",
		"date('2024-01-01') IS NOT NULL AND datetime('2024-01-01T00:00:00Z') IS NOT NULL",
		"date.truncate('day', date.transaction()) = date.transaction()",
		"datetime.truncate('day', datetime.transaction('UTC')).year > 0",
		"localdatetime.truncate('day', localdatetime.transaction('UTC')).year > 0",
		"time.truncate('hour', time.transaction('UTC')).hour >= 0",
		"localtime.truncate('hour', localtime.transaction('UTC')).hour >= 0",
	} {
		if err := validateAuthRuleCondition(condition); err != nil {
			t.Errorf("valid native tag condition rejected: %q: %v", condition, err)
		}
	}
}

func TestNonBooleanAuthRuleConditionsAreAcceptedAndFailClosed(t *testing.T) {
	for _, condition := range []string{
		"1",
		"'finance'",
		"[true]",
		"{allowed: true}",
		"1 + 2",
		"toInteger('1')",
		"range(1, 2)",
		"NOT 1",
		"true AND 1",
		"any(value IN [1] WHERE 1)",
		"CASE WHEN 1 THEN true ELSE false END",
		"CASE WHEN true THEN 1 ELSE 2 END",
	} {
		t.Run(condition, func(t *testing.T) {
			if err := validateAuthRuleCondition(condition); err != nil {
				t.Fatalf("valid expression rejected at rule definition time: %v", err)
			}
			if authRuleMatchesContext(AuthRule{Condition: condition, Enabled: true}, nil, nil) {
				t.Fatal("non-boolean condition granted the rule's roles")
			}
		})
	}
}

func TestAuthRuleHelperEdgeCases(t *testing.T) {
	// Provider-aware matching must use the same fail-closed behavior as the
	// transaction-time authorization path when no ABAC provider is configured.
	rule := AuthRule{Condition: "true", Enabled: true}
	if authRuleMatchesUserWithProviders(rule, User{}, nil) {
		t.Fatal("auth rule matched without an enabled provider")
	}
	if !authRuleMatchesUserWithProviders(rule, User{}, map[string]bool{"native": true}) {
		t.Fatal("auth rule did not match with the native provider enabled")
	}

	input := map[string]any{
		"profile": map[string]any{"regions": []any{"eu", "us"}},
		"tags":    []string{"finance"},
	}
	cloned := cloneAuthAttributes(input)
	cloned["profile"].(map[string]any)["regions"].([]any)[0] = "mutated"
	cloned["tags"].([]string)[0] = "mutated"
	if input["profile"].(map[string]any)["regions"].([]any)[0] != "eu" || input["tags"].([]string)[0] != "finance" {
		t.Fatal("cloneAuthAttributes retained nested map/list aliases")
	}
	if cloneAuthAttributes(nil) != nil || cloneAuthAttributeValue(42) != 42 {
		t.Fatal("nil map or scalar clone changed its value")
	}

	privileges := []Privilege{{Action: "SHOW USER"}, {Action: "ACCESS"}, {Action: "CREATE INDEX"}}
	sortPrivileges(privileges)
	if got := []string{privileges[0].Action, privileges[1].Action, privileges[2].Action}; !reflect.DeepEqual(got, []string{"ACCESS", "CREATE INDEX", "SHOW USER"}) {
		t.Fatalf("sortPrivileges order = %v", got)
	}
	for _, tc := range []struct {
		privilege Privilege
		want      string
	}{
		{Privilege{Scope: "GRAPH", EntityKind: "NODE", Elements: []string{"Person"}}, "NODE(Person)"},
		{Privilege{Scope: "FILE", Graph: "https://example.test/data.csv"}, "https://example.test/data.csv"},
		{Privilege{Scope: "GRAPH", PathPattern: "(a)-[r]->(b)"}, "PATTERN((a)-[r]->(b))"},
		{Privilege{Scope: "GRAPH", Predicate: "n.active", PatternProperties: "{active: true}"}, "PATTERN({active: true})"},
		{Privilege{Scope: "DATABASE"}, "database"},
	} {
		if got := privilegeDisplaySegment(tc.privilege); got != tc.want {
			t.Errorf("privilegeDisplaySegment(%#v) = %q, want %q", tc.privilege, got, tc.want)
		}
	}

	start, end, value := findAuthRuleEnabledClause(`'SET ENABLED false' SET ENABLED true`, regexp.MustCompile(`(?is)^SET\s+ENABLED\s+(TRUE|FALSE)`))
	if start < 0 || end <= start || value != "true" {
		t.Fatal("enabled clause after a quoted decoy was not found")
	}
}

func TestFindAuthRuleEnabledClauseSkipsNestedAndAdjacentDecoys(t *testing.T) {
	clause := regexp.MustCompile(`(?is)^SET\s+ENABLED\s+(TRUE|FALSE)`)
	tests := []struct {
		name, input, want string
		found             bool
	}{
		{
			name:  "quoted keyword inside nested map/list",
			input: `SET CONDITION {text: 'SET ENABLED false', nested: [1, {value: 2}]} SET ENABLED true`,
			want:  "true",
			found: true,
		},
		{
			name:  "keyword inside parentheses",
			input: `SET CONDITION exists((SET ENABLED true)) SET ENABLED false`,
			want:  "false",
			found: true,
		},
		{
			name:  "keyword without a separating whitespace",
			input: `SET CONDITION fooSET ENABLED false`,
		},
		{
			name:  "no enabled clause",
			input: `SET CONDITION true`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			start, end, got := findAuthRuleEnabledClause(test.input, clause)
			if !test.found {
				if start != -1 || end != -1 || got != "" {
					t.Fatalf("clause = (%d, %d, %q), want no clause", start, end, got)
				}
				return
			}
			if start != strings.LastIndex(test.input, "SET ENABLED") || end <= start || !strings.EqualFold(got, test.want) {
				t.Fatalf("clause = (%d, %d, %q), want final SET ENABLED %s", start, end, got, test.want)
			}
		})
	}
}

func TestAuthRuleParsingAndEvaluationEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		expression string
		want       []string
		wantErr    bool
	}{
		{expression: "'finance'", want: []string{"finance"}},
		{expression: "['finance', 'finance', 'audit']", want: []string{"finance", "audit"}},
		{expression: "$tags", want: []string{"finance", "audit"}},
		{expression: "1", wantErr: true},
		{expression: "['finance', 1]", wantErr: true},
		{expression: "unknown(", wantErr: true},
	} {
		params := cypher.Params{"tags": []any{"finance", "audit"}}
		got, err := evaluateUserTags(tc.expression, params)
		if (err != nil) != tc.wantErr || (!tc.wantErr && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("evaluateUserTags(%q) = %#v, %v; want %#v, err=%v", tc.expression, got, err, tc.want, tc.wantErr)
		}
	}

	for _, tc := range []struct {
		input string
		want  bool
	}{
		{input: "(a, b)", want: false},
		{input: "'a,b'", want: false},
		{input: "a, b", want: true},
		{input: "{a: [1, 2]}, b", want: true},
	} {
		if got := hasTopLevelComma(tc.input); got != tc.want {
			t.Errorf("hasTopLevelComma(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	for _, input := range []string{`'it\'s'`, `"a""b"`, "`escaped``name`", "'unterminated"} {
		end, ok := skipCypherLiteral(input, 0)
		if !ok || end != len(input) {
			t.Errorf("skipCypherLiteral(%q) = %d, %v; want %d, true", input, end, ok, len(input))
		}
	}
	if end, ok := skipCypherLiteral("plain", 0); ok || end != 0 {
		t.Errorf("skipCypherLiteral(plain) = %d, %v; want 0, false", end, ok)
	}
	if close, ok := matchingCypherParen("(x", 0); ok || close != 0 {
		t.Errorf("matchingCypherParen on unclosed expression = %d, %v", close, ok)
	}
	if close, ok := matchingCypherParen("(')')", 0); !ok || close != 4 {
		t.Errorf("matchingCypherParen with quoted delimiter = %d, %v; want 4, true", close, ok)
	}
	for _, condition := range []string{
		"abac.oidc.user_attribute(",
		"abac.oidc.user_attribute() = 'x'",
		"abac.oidc.user_attribute('a', 'b') = 'x'",
	} {
		if _, err := replaceOIDCUserAttributes(condition, nil, false); err == nil {
			t.Errorf("replaceOIDCUserAttributes accepted malformed accessor %q", condition)
		}
	}
	for _, expression := range []string{"unknown(", "date()", "abac.native.user_tags()"} {
		if err := validateAuthRuleClaimKeyExpression(expression); err == nil {
			t.Errorf("validateAuthRuleClaimKeyExpression accepted %q", expression)
		}
	}
	quoted := "\"escaped\\\" quote\" + 'doubled''quote' + `escaped``identifier`"
	if got := replaceCypherCallsOutsideLiterals(quoted+" isEmpty(x)", regexp.MustCompile(`(?i)isEmpty\s*\([^)]*\)`), func(string) string { return "replacement" }); !strings.Contains(got, "replacement") || strings.Contains(got, `"replacement"`) {
		t.Errorf("replaceCypherCallsOutsideLiterals corrupted literals or skipped call: %q", got)
	}

	if ops, err := parseUserTagOperations("REMOVE ALL TAGS; SET TAGS ['finance']"); err == nil || ops != nil {
		t.Fatalf("REMOVE ALL TAGS with a value accepted subsequent operation: %#v, %v", ops, err)
	}
	if next := findNextUserTagOperation(`['REMOVE TAGS', "ADD TAG x"] ADD TAGS ['audit']`, 0); next < 0 {
		t.Fatal("tag operation scanner did not find the operation after quoted decoys")
	}
}

func TestAuthRuleEvaluationFailsClosed(t *testing.T) {
	for _, condition := range []string{
		"true", "false", "'finance' IN abac.native.user_tags()",
		"time.transaction('UTC').hour >= 0 AND time.transaction('UTC').hour < 24",
		"date.truncate('day', date.transaction()) = date.transaction()",
		"datetime.truncate('day', datetime.transaction('UTC')).year > 0",
		"localdatetime.truncate('day', localdatetime.transaction('UTC')).year > 0",
		"time.truncate('hour', time.transaction('UTC')).hour >= 0",
		"localtime.truncate('hour', localtime.transaction('UTC')).hour >= 0",
	} {
		allowed := authRuleMatches(AuthRule{Condition: condition, Enabled: true}, []string{"finance"})
		want := condition == "true" || condition == "'finance' IN abac.native.user_tags()" || condition == "time.transaction('UTC').hour >= 0 AND time.transaction('UTC').hour < 24" || strings.Contains(condition, ".truncate(")
		if allowed != want {
			t.Errorf("condition %q matched=%v, want %v", condition, allowed, want)
		}
	}
}

func TestOIDCClaimsDriveAuthRulesAndStayUserScoped(t *testing.T) {
	providedClaims := map[string]any{"department": "finance", "profile": map[string]any{"region": "eu"}}
	copiedUsers := copyUsers(map[string]User{"alice": {OIDCClaims: providedClaims}})
	providedClaims["department"] = "sales"
	providedClaims["profile"].(map[string]any)["region"] = "us"
	if copiedUsers["alice"].OIDCClaims["department"] != "finance" || copiedUsers["alice"].OIDCClaims["profile"].(map[string]any)["region"] != "eu" {
		t.Fatal("server user copy retained mutable references to OIDC claim data")
	}
	server := &Server{
		users: map[string]User{
			"alice": {OIDCClaims: copiedUsers["alice"].OIDCClaims},
			"bob":   {OIDCClaims: map[string]any{"department": "sales"}},
		},
		authRules: map[string]AuthRule{
			"finance": {Name: "finance", Enabled: true, Condition: "abac.oidc.user_attribute(toLower('DEPARTMENT')) = 'finance' AND abac.oidc.user_attribute('profile').region = 'eu'", Roles: []string{"finance_reader"}},
		},
	}
	server.oidcProviders = map[string]configuredOIDCProvider{"oidc": {issuer: "https://issuer.invalid", clientID: "grafqlite"}}
	if err := server.ConfigureABACAuthorizationProviders("oidc"); err != nil {
		t.Fatal(err)
	}
	alice, aliceOK := server.lookupUser("alice")
	if !aliceOK || !hasAuthTestRole(alice.Roles, "finance_reader") {
		t.Fatalf("OIDC claim auth rule did not add its role: user=%#v ok=%v", alice, aliceOK)
	}
	bob, bobOK := server.lookupUser("bob")
	if !bobOK || hasAuthTestRole(bob.Roles, "finance_reader") {
		t.Fatalf("OIDC claims leaked across users: user=%#v ok=%v", bob, bobOK)
	}
	missingClaim := AuthRule{Enabled: true, Condition: "abac.oidc.user_attribute('unknown') IS NULL"}
	if !authRuleMatchesUser(missingClaim, server.users["bob"]) {
		t.Fatal("a missing OIDC claim did not evaluate to null")
	}
	literalClaimKey := AuthRule{Enabled: true, Condition: "abac.oidc.user_attribute('unsupported()') IS NULL"}
	if err := validateAuthRuleCondition(literalClaimKey.Condition); err != nil || !authRuleMatchesUser(literalClaimKey, server.users["bob"]) {
		t.Fatalf("function-looking text in an OIDC claim key was treated as a call: validation=%v match=%v", err, authRuleMatchesUser(literalClaimKey, server.users["bob"]))
	}
	literalABACClaimKey := AuthRule{Enabled: true, Condition: "abac.oidc.user_attribute('abac.literal') IS NULL"}
	if err := validateAuthRuleCondition(literalABACClaimKey.Condition); err != nil || !authRuleMatchesUser(literalABACClaimKey, server.users["bob"]) {
		t.Fatalf("ABAC-looking text in an OIDC claim key was treated as a nested accessor: validation=%v match=%v", err, authRuleMatchesUser(literalABACClaimKey, server.users["bob"]))
	}
	literalSentinelClaimKey := AuthRule{Enabled: true, Condition: "abac.oidc.user_attribute('__nested_abac_provider__') IS NULL"}
	if err := validateAuthRuleCondition(literalSentinelClaimKey.Condition); err != nil || !authRuleMatchesUser(literalSentinelClaimKey, server.users["bob"]) {
		t.Fatalf("sentinel-looking OIDC claim key was treated as a nested accessor: validation=%v match=%v", err, authRuleMatchesUser(literalSentinelClaimKey, server.users["bob"]))
	}
	for _, invalid := range []string{
		"abac.oidc.user_attribute(claim) = 'finance'",
		"abac.oidc.user_attribute(unsupported('department')) = 'finance'",
		"abac.oidc.user_attribute(date()) = 'finance'",
		"abac.oidc.user_attribute('department', 'region') = 'finance'",
		"abac.jwt.user_attribute('department') = 'finance'",
	} {
		if err := validateAuthRuleCondition(invalid); err == nil {
			t.Errorf("invalid or unsupported auth-rule attribute accessor accepted: %q", invalid)
		}
	}
	literalCondition := `"abac.oidc.user_attribute('department')" = "abac.oidc.user_attribute('department')"`
	if err := validateAuthRuleCondition(literalCondition); err != nil || !authRuleMatches(AuthRule{Condition: literalCondition, Enabled: true}, nil) {
		t.Fatalf("attribute-looking text inside a string literal was rewritten: validation=%v match=%v", err, authRuleMatches(AuthRule{Condition: literalCondition, Enabled: true}, nil))
	}
}

func TestABACAuthorizationProviderAllowlist(t *testing.T) {
	server := &Server{
		users: map[string]User{},
		authRules: map[string]AuthRule{
			"native-rule":   {Name: "native-rule", Enabled: true, Condition: "'finance' IN abac.native.user_tags()", Roles: []string{"native_reader"}},
			"oidc-rule":     {Name: "oidc-rule", Enabled: true, Condition: "abac.oidc.user_attribute('department') = 'finance'", Roles: []string{"oidc_reader"}},
			"temporal-rule": {Name: "temporal-rule", Enabled: true, Condition: "time.transaction('UTC').hour >= 0 AND time.transaction('UTC').hour < 24", Roles: []string{"temporal_reader"}},
		},
	}
	server.users["alice"] = User{Tags: []string{"finance"}, OIDCClaims: map[string]any{"department": "finance"}}
	if user, ok := server.lookupUser("alice"); !ok || len(user.Roles) != 0 {
		t.Fatalf("unconfigured ABAC providers must leave rules inactive: user=%#v ok=%v", user, ok)
	}

	if err := server.ConfigureABACAuthorizationProviders(" native "); err != nil {
		t.Fatal(err)
	}
	user, ok := server.lookupUser("alice")
	if !ok || !hasAuthTestRole(user.Roles, "native_reader") || hasAuthTestRole(user.Roles, "oidc_reader") || !hasAuthTestRole(user.Roles, "temporal_reader") {
		t.Fatalf("native-only ABAC providers produced roles %#v, want native_reader and temporal_reader", user.Roles)
	}

	if err := server.ConfigureABACAuthorizationProviders("oidc"); err == nil {
		t.Fatal("OIDC ABAC provider accepted without a configured issuer")
	}
	server.usersMu.Lock()
	server.oidcProviders = map[string]configuredOIDCProvider{"work": {issuer: "https://issuer.invalid", clientID: "neo4j"}}
	server.usersMu.Unlock()
	if err := server.ConfigureABACAuthorizationProviders("OIDC"); err != nil {
		t.Fatal(err)
	}
	user, ok = server.lookupUser("alice")
	if !ok || hasAuthTestRole(user.Roles, "native_reader") || !hasAuthTestRole(user.Roles, "oidc_reader") || !hasAuthTestRole(user.Roles, "temporal_reader") {
		t.Fatalf("OIDC-only ABAC providers produced roles %#v, want oidc_reader and temporal_reader", user.Roles)
	}

	if err := server.ConfigureABACAuthorizationProviders(); err != nil {
		t.Fatal(err)
	}
	user, ok = server.lookupUser("alice")
	if !ok || hasAuthTestRole(user.Roles, "native_reader") || hasAuthTestRole(user.Roles, "oidc_reader") || hasAuthTestRole(user.Roles, "temporal_reader") {
		t.Fatalf("empty ABAC provider list must disable rules; roles=%#v", user.Roles)
	}
	for _, invalid := range [][]string{{"ldap"}, {"native", "native"}} {
		if err := server.ConfigureABACAuthorizationProviders(invalid...); err == nil {
			t.Errorf("invalid ABAC provider list %v was accepted", invalid)
		}
	}
}

func hasAuthTestRole(roles []string, wanted string) bool {
	for _, role := range roles {
		if strings.EqualFold(role, wanted) {
			return true
		}
	}
	return false
}

func TestAuthRuleConditionsAllowNeo4jPureFunctionSurface(t *testing.T) {
	tests := []struct {
		name      string
		condition string
	}{
		{"absolute value", "abs(-2) = 2"},
		{"ceiling", "ceil(1.1) = 2"},
		{"floor", "floor(1.9) = 1"},
		{"is nan", "isNaN(1.0) = false"},
		{"round", "round(1.1, 0) = 1.0"},
		{"sign", "sign(-2) = -1"},
		{"range", "range(1, 3) = [1, 2, 3]"},
		{"reduce", "reduce(total = 0, n IN [1, 2, 3] | total + n) = 6"},
		{"allReduce", "allReduce(total = 0, n IN [1, 2, 3] | total + n, total <= 6)"},
		{"reverse", "reverse([1, 2]) = [2, 1]"},
		{"tail", "tail([1, 2]) = [2]"},
		{"toBooleanList", "toBooleanList(['true']) = [true]"},
		{"toFloatList", "toFloatList(['1.5']) = [1.5]"},
		{"toIntegerList", "toIntegerList(['2']) = [2]"},
		{"toStringList", "toStringList([2]) = ['2']"},
		{"isEmpty", "isEmpty([])"},
		{"head", "head([1, 2]) = 1"},
		{"last", "last([1, 2]) = 2"},
		{"toBooleanOrNull", "toBooleanOrNull('true') = true"},
		{"toFloatOrNull", "toFloatOrNull('1.5') = 1.5"},
		{"toIntegerOrNull", "toIntegerOrNull('2') = 2"},
		{"toStringOrNull", "toStringOrNull(2) = '2'"},
		{"btrim", "btrim(' x ') = 'x'"},
		{"lower aliases", "lower('A') = 'a' AND upper('a') = 'A'"},
		{"split", "split('a,b', ',')[0] = 'a'"},
		{"character length aliases", "char_length('ab') = 2 AND character_length('ab') = 2"},
		{"nullIf", "nullIf(1, 2) = 1"},
		{"duration between", "duration.between(date('2020-01-01'), date('2020-01-03')) = duration('P2D')"},
		{"duration in seconds", "duration.inSeconds(localdatetime('2020-01-01T00:00:00'), localdatetime('2020-01-01T00:00:01')) = duration('PT1S')"},
		{"duration in days", "duration.inDays(date('2020-01-01'), date('2020-01-03')) = duration('P2D')"},
		{"duration in months", "duration.inMonths(date('2020-01-01'), date('2021-01-01')) = duration('P1Y')"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateAuthRuleCondition(test.condition); err != nil {
				t.Fatalf("Neo4j-supported pure condition was rejected: %v", err)
			}
			if !authRuleMatches(AuthRule{Condition: test.condition, Enabled: true}, nil) {
				t.Fatal("valid pure-function condition evaluated false")
			}
		})
	}
}

func TestAuthRuleSetSharesOneTransactionClock(t *testing.T) {
	transactionTime := time.Date(2025, time.March, 4, 12, 59, 59, 0, time.UTC)
	rules := []AuthRule{
		{Name: "date", Enabled: true, Condition: "date.transaction('UTC') = date('2025-03-04')", Roles: []string{"calendar_reader"}},
		{Name: "hour", Enabled: true, Condition: "time.transaction('UTC').hour = 12", Roles: []string{"midday_reader"}},
		{Name: "datetime", Enabled: true, Condition: "datetime.transaction('UTC').year = 2025", Roles: []string{"year_reader"}},
		{Name: "wrong-hour", Enabled: true, Condition: "time.transaction('UTC').hour = 13", Roles: []string{"wrong_reader"}},
		{Name: "disabled", Enabled: false, Condition: "true", Roles: []string{"disabled_reader"}},
	}
	user := User{Roles: []string{"base"}}
	got := authRuleGrantedRoles(rules, user, map[string]bool{"native": true}, transactionTime)
	want := []string{"base", "calendar_reader", "midday_reader", "year_reader"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("roles evaluated at one auth transaction clock = %v, want %v", got, want)
	}
	// The same persisted condition is reevaluated against the next auth event's
	// clock; it must not retain a clock captured when the prior user was loaded.
	next := authRuleGrantedRoles(rules, user, map[string]bool{"native": true}, transactionTime.Add(time.Hour))
	wantNext := []string{"base", "calendar_reader", "year_reader", "wrong_reader"}
	if !reflect.DeepEqual(next, wantNext) {
		t.Fatalf("roles evaluated at next auth transaction clock = %v, want %v", next, wantNext)
	}
}

func TestUserTagMutationVariantsPersist(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Roles: []string{"admin"}},
		"alice": {Tags: []string{"finance", "auditor"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, params cypher.Params) {
		t.Helper()
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, params); err != nil || !handled {
			t.Fatalf("user tag mutation %q: handled=%v err=%v", query, handled, err)
		}
	}
	run("CREATE USER carol SET PASSWORD 'carol-secret' CHANGE NOT REQUIRED SET TAGS $tags", cypher.Params{"tags": []any{"finance", "auditor"}})
	carol, ok := server.lookupUser("carol")
	if !ok || !reflect.DeepEqual(carol.Tags, []string{"finance", "auditor"}) {
		t.Fatalf("CREATE USER parameter tags=%#v exists=%v", carol.Tags, ok)
	}
	run("CREATE USER dave SET PASSWORD 'dave-secret' SET TAGS ['one', 'two']", nil)
	dave, ok := server.lookupUser("dave")
	if !ok || !reflect.DeepEqual(dave.Tags, []string{"one", "two"}) {
		t.Fatalf("CREATE USER literal tags=%#v exists=%v", dave.Tags, ok)
	}
	run("ALTER USERS alice, dave REMOVE TAGS 'auditor' ADD TAGS ['shared', 'reviewer']", nil)
	alice, _ := server.lookupUser("alice")
	dave, _ = server.lookupUser("dave")
	if !reflect.DeepEqual(alice.Tags, []string{"finance", "shared", "reviewer"}) || !reflect.DeepEqual(dave.Tags, []string{"one", "two", "shared", "reviewer"}) {
		t.Fatalf("multi-user REMOVE/ADD tags: alice=%#v dave=%#v", alice.Tags, dave.Tags)
	}
	beforeBatchFailureAlice, beforeBatchFailureDave := append([]string(nil), alice.Tags...), append([]string(nil), dave.Tags...)
	for _, query := range []string{
		`ALTER USERS alice, missing ADD TAGS ['not-committed']`,
		`ALTER USERS alice, dave ADD TAGS ['not-committed'] REMOVE TAGS ['shared']`,
		`ALTER USERS alice, dave ADD TAGS ['not-committed'] SET TAGS [1]`,
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); !handled || err == nil {
			t.Errorf("invalid or non-atomic ALTER USERS %q: handled=%v err=%v", query, handled, err)
		}
		alice, _ = server.lookupUser("alice")
		dave, _ = server.lookupUser("dave")
		if !reflect.DeepEqual(alice.Tags, beforeBatchFailureAlice) || !reflect.DeepEqual(dave.Tags, beforeBatchFailureDave) {
			t.Fatalf("failed ALTER USERS partially changed tags for %q: alice=%#v dave=%#v", query, alice.Tags, dave.Tags)
		}
	}
	run("ALTER USERS alice, missing IF EXISTS ADD TAGS $newTags", cypher.Params{"newTags": []any{"if-exists"}})
	alice, _ = server.lookupUser("alice")
	if !reflect.DeepEqual(alice.Tags, append(beforeBatchFailureAlice, "if-exists")) {
		t.Fatalf("ALTER USERS IF EXISTS tags=%#v", alice.Tags)
	}
	run("ALTER USER alice ADD TAGS $tags", cypher.Params{"tags": []any{"auditor", "analyst"}})
	user, _ := server.lookupUser("alice")
	if !reflect.DeepEqual(user.Tags, []string{"finance", "shared", "reviewer", "if-exists", "auditor", "analyst"}) {
		t.Fatalf("ADD TAGS tags=%#v", user.Tags)
	}
	run("ALTER USER alice REMOVE TAG 'auditor'", nil)
	user, _ = server.lookupUser("alice")
	if !reflect.DeepEqual(user.Tags, []string{"finance", "shared", "reviewer", "if-exists", "analyst"}) {
		t.Fatalf("REMOVE TAG tags=%#v", user.Tags)
	}
	run("ALTER USER alice SET TAG 'finance'", nil)
	run("ALTER USER alice SET TAGS ['SET TAGS', 'base'] ADD TAGS ['plus', 'SET TAGS'] REMOVE TAGS 'base' ADD TAGS $extra", cypher.Params{"extra": []any{"last"}})
	user, _ = server.lookupUser("alice")
	if !reflect.DeepEqual(user.Tags, []string{"SET TAGS", "plus", "last"}) {
		t.Fatalf("ordered multi-clause tag update = %#v", user.Tags)
	}
	run("ALTER USER alice SET STATUS SUSPENDED SET TAGS ['combined', 'combined']", nil)
	user, _ = server.lookupUser("alice")
	if !user.Suspended || !reflect.DeepEqual(user.Tags, []string{"combined"}) {
		t.Fatalf("combined status and tag update = suspended:%v tags:%#v", user.Suspended, user.Tags)
	}
	combined, err := parseAlterUserOptions("REMOVE TAGS 'combined' ADD TAGS coalesce($tags, []) SET STATUS ACTIVE", nil)
	if err != nil || len(combined.tagOperations) != 2 || combined.tagOperations[0].expression != "'combined'" || combined.tagOperations[1].expression != "coalesce($tags, [])" || combined.suspended == nil {
		cleaned, operations, extractErr := extractAlterUserTagOperations("REMOVE TAGS 'combined' ADD TAGS coalesce($tags, []) SET STATUS ACTIVE")
		t.Fatalf("parse combined ALTER USER options = %#v err=%v; extracted=%q ops=%#v extractErr=%v", combined, err, cleaned, operations, extractErr)
	}
	run("ALTER USER alice REMOVE TAGS 'combined' ADD TAGS coalesce($tags, []) SET STATUS ACTIVE", cypher.Params{"tags": []any{"from-parameter"}})
	user, _ = server.lookupUser("alice")
	if user.Suspended || !reflect.DeepEqual(user.Tags, []string{"from-parameter"}) {
		t.Fatalf("combined tag-expression and status update = suspended:%v tags:%#v", user.Suspended, user.Tags)
	}
	run("ALTER USER alice SET PASSWORD 'combined-secret' ADD TAGS ['password-change']", nil)
	user, _ = server.lookupUser("alice")
	if !verifyPassword(user, "combined-secret") || !reflect.DeepEqual(user.Tags, []string{"from-parameter", "password-change"}) {
		t.Fatalf("combined password and tag update = password:%v tags:%#v", verifyPassword(user, "combined-secret"), user.Tags)
	}
	beforeInvalidUpdate := append([]string(nil), user.Tags...)
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice SET TAGS ['not-committed'] ADD TAGS [1]", nil); !handled || err == nil {
		t.Fatalf("invalid multi-clause update handled=%v err=%v", handled, err)
	}
	user, _ = server.lookupUser("alice")
	if !reflect.DeepEqual(user.Tags, beforeInvalidUpdate) {
		t.Fatalf("invalid multi-clause update partially changed tags: %#v", user.Tags)
	}
	run("ALTER USER alice REMOVE ALL TAGS", nil)
	user, _ = server.lookupUser("alice")
	if len(user.Tags) != 0 {
		t.Fatalf("REMOVE ALL TAGS tags=%#v", user.Tags)
	}
	reopened := NewServerWithUsers(d, "neo4j", nil)
	user, ok = reopened.lookupUser("alice")
	if !ok || len(user.Tags) != 0 {
		t.Fatalf("persisted REMOVE ALL TAGS user=%#v exists=%v", user, ok)
	}
}

func TestAlterUsersTagsRequireUserAndMetadataPrivileges(t *testing.T) {
	query := `ALTER USERS alice, bob ADD TAGS ['team']`
	server := &Server{
		users:          map[string]User{"operator": {Roles: []string{"tag_editor"}}},
		rolePrivileges: map[string][]Privilege{"tag_editor": {}},
	}
	requester := &connState{principal: "operator", roles: []string{"tag_editor"}}
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("ALTER USERS bypassed ALTER USER and SET USER METADATA privileges")
	}
	server.rolePrivileges["tag_editor"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "ALTER USER"}}
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("ALTER USER alone authorized ALTER USERS tag changes")
	}
	server.rolePrivileges["tag_editor"] = append(server.rolePrivileges["tag_editor"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SET USER METADATA"})
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("both ALTER USER and SET USER METADATA rejected ALTER USERS: %v", err)
	}
	server.rolePrivileges["tag_editor"] = append(server.rolePrivileges["tag_editor"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "SET USER METADATA"})
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("DENY SET USER METADATA did not override ALTER USERS grants")
	}
}

func TestAlterUserTagsRequireMetadataPrivilegeForQuotedAndUnquotedUsers(t *testing.T) {
	queries := []string{`ALTER USER alice ADD TAGS ['team']`, "ALTER USER `alice` ADD TAGS ['team']"}
	server := &Server{
		users:          map[string]User{"operator": {Roles: []string{"tag_editor"}}},
		rolePrivileges: map[string][]Privilege{"tag_editor": {}},
	}
	requester := &connState{principal: "operator", roles: []string{"tag_editor"}}
	for _, query := range queries {
		if err := server.authorizeQuery(requester, query); err == nil {
			t.Fatalf("tag change succeeded without SET USER METADATA: %s", query)
		}
	}
	server.rolePrivileges["tag_editor"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SET USER METADATA"}}
	for _, query := range queries {
		if err := server.authorizeQuery(requester, query); err != nil {
			t.Fatalf("SET USER METADATA alone rejected tag change %q: %v", query, err)
		}
	}
	server.rolePrivileges["tag_editor"] = append(server.rolePrivileges["tag_editor"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "ALTER USER"})
	for _, query := range queries {
		if err := server.authorizeQuery(requester, query); err != nil {
			t.Fatalf("DENY ALTER USER unexpectedly blocked metadata tag change %q: %v", query, err)
		}
	}
	server.rolePrivileges["tag_editor"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "SET USER METADATA"},
		{Effect: "DENY", Scope: "DBMS", Action: "SET USER METADATA"},
	}
	for _, query := range queries {
		if err := server.authorizeQuery(requester, query); err == nil {
			t.Fatalf("DENY SET USER METADATA did not block tag change %q", query)
		}
	}
}

func TestCombinedAlterUserTagsRequireMetadataAndStatusPrivileges(t *testing.T) {
	query := `ALTER USER alice SET STATUS SUSPENDED SET TAGS ['team']`
	server := &Server{
		users:          map[string]User{"operator": {Roles: []string{"tag_editor"}}},
		rolePrivileges: map[string][]Privilege{"tag_editor": {{Effect: "GRANT", Scope: "DBMS", Action: "SET USER STATUS"}}},
	}
	requester := &connState{principal: "operator", roles: []string{"tag_editor"}}
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("SET USER STATUS alone authorized a tag mutation")
	}
	server.rolePrivileges["tag_editor"] = append(server.rolePrivileges["tag_editor"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SET USER METADATA"})
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("SET USER STATUS and SET USER METADATA rejected combined update: %v", err)
	}
	server.rolePrivileges["tag_editor"] = append(server.rolePrivileges["tag_editor"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "SET USER METADATA"})
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("DENY SET USER METADATA did not block combined update")
	}
}

func TestParseUserTagOperationsPreservesNestedAndQuotedText(t *testing.T) {
	operations, err := parseUserTagOperations(`SET TAGS ['ADD TAGS', toLower('REMOVE TAGS')] ADD TAGS coalesce($tags, []) REMOVE ALL TAGS`)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) != 3 || operations[0].kind != "SET" || operations[1].kind != "ADD" || operations[2].kind != "REMOVE ALL" || operations[0].expression != `['ADD TAGS', toLower('REMOVE TAGS')]` || operations[1].expression != `coalesce($tags, [])` {
		t.Fatalf("parsed operations = %#v", operations)
	}
	for _, invalid := range []string{"SET TAGS", "SET TAGS ['x'] ADD TAGS", "REMOVE ALL TAGS 'x'"} {
		if _, err := parseUserTagOperations(invalid); err == nil {
			t.Errorf("invalid operations parsed: %q", invalid)
		}
	}
}

func TestCreateUserTagsRequireMetadataPrivilege(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":   {Roles: []string{"admin"}},
		"creator": {Roles: []string{"user_creator"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{"CREATE ROLE user_creator", "GRANT CREATE USER ON DBMS TO user_creator"} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("admin %q: handled=%v err=%v", query, handled, err)
		}
	}
	creator := &connState{principal: "creator", roles: []string{"user_creator"}}
	withTags := "CREATE USER tagged SET PASSWORD 'tagged-secret' SET TAGS ['finance']"
	if err := server.authorizeQuery(creator, withTags); err == nil {
		t.Fatal("CREATE USER SET TAGS succeeded without SET USER METADATA")
	}
	if err := server.authorizeQuery(creator, "CREATE USER plain SET PASSWORD 'plain-secret'"); err != nil {
		t.Fatalf("CREATE USER without tags required extra metadata privilege: %v", err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT SET USER METADATA ON DBMS TO user_creator", nil); err != nil || !handled {
		t.Fatalf("grant SET USER METADATA: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(creator, withTags); err != nil {
		t.Fatalf("CREATE USER SET TAGS rejected after metadata grant: %v", err)
	}
}

func TestAuthRuleCatalogValidationAndPersistenceRollback(t *testing.T) {
	server := &Server{
		usersPath:      filepath.Join(t.TempDir(), "missing", "auth.json"),
		authRules:      map[string]AuthRule{"existing": {Name: "existing", Condition: "true", Enabled: true, Roles: []string{"reader"}}},
		rolePrivileges: map[string][]Privilege{"custom": nil, "denied": {{Effect: "DENY", Action: "READ"}}},
	}
	if _, _, err := server.createAuthRule(false, "bad", false, "", true); err == nil {
		t.Fatal("empty auth-rule condition was accepted")
	}
	if _, _, err := server.createAuthRule(true, "existing", true, "true", true); err == nil {
		t.Fatal("CREATE OR REPLACE AUTH RULE accepted IF NOT EXISTS")
	}
	if _, _, err := server.createAuthRule(false, "existing", false, "true", true); err == nil {
		t.Fatal("duplicate auth rule was accepted")
	}
	if _, handled, err := server.createAuthRule(false, "existing", true, "true", true); err != nil || !handled {
		t.Fatalf("CREATE AUTH RULE IF NOT EXISTS: handled=%v err=%v", handled, err)
	}
	if _, _, err := server.createAuthRule(false, "new", false, "true", true); err == nil {
		t.Fatal("auth-rule create persistence failure was ignored")
	}
	if _, exists := server.authRules["new"]; exists {
		t.Fatal("failed create left an in-memory auth rule")
	}
	if _, handled, err := server.alterAuthRule("missing", true, "SET ENABLED false"); err != nil || !handled {
		t.Fatalf("ALTER AUTH RULE IF EXISTS: handled=%v err=%v", handled, err)
	}
	for _, options := range []string{"", "SET CONDITION unsupported(value)", "SET ENABLED maybe"} {
		if _, _, err := server.alterAuthRule("existing", false, options); err == nil {
			t.Errorf("invalid ALTER AUTH RULE options accepted: %q", options)
		}
	}
	if _, _, err := server.alterAuthRule("absent", false, "SET ENABLED false"); err == nil {
		t.Fatal("ALTER AUTH RULE accepted an unknown name")
	}
	if _, _, err := server.alterAuthRule("existing", false, "SET ENABLED false"); err == nil {
		t.Fatal("auth-rule alter persistence failure was ignored")
	}
	if !server.authRules["existing"].Enabled {
		t.Fatal("failed alter changed enabled state in memory")
	}
	if _, handled, err := server.dropAuthRule("absent", true); err != nil || !handled {
		t.Fatalf("DROP AUTH RULE IF EXISTS: handled=%v err=%v", handled, err)
	}
	if _, _, err := server.dropAuthRule("absent", false); err == nil {
		t.Fatal("DROP AUTH RULE accepted an unknown name")
	}
	if _, _, err := server.dropAuthRule("existing", false); err == nil {
		t.Fatal("auth-rule drop persistence failure was ignored")
	}
	if _, exists := server.authRules["existing"]; !exists {
		t.Fatal("failed drop removed the auth rule from memory")
	}
	if _, handled, err := server.renameAuthRule("absent", "new", true); err != nil || !handled {
		t.Fatalf("RENAME AUTH RULE IF EXISTS: handled=%v err=%v", handled, err)
	}
	if _, _, err := server.renameAuthRule("absent", "new", false); err == nil {
		t.Fatal("RENAME AUTH RULE accepted an unknown name")
	}
	if _, _, err := server.renameAuthRule("existing", "existing", false); err == nil {
		t.Fatal("RENAME AUTH RULE accepted a duplicate target")
	}
	if _, _, err := server.renameAuthRule("existing", "new", false); err == nil {
		t.Fatal("auth-rule rename persistence failure was ignored")
	}
	if _, exists := server.authRules["existing"]; !exists {
		t.Fatal("failed rename lost the original auth rule")
	}
	if _, _, err := server.changeAuthRuleRoles("missing", "existing", true); err == nil {
		t.Fatal("auth-rule assignment accepted an unknown role")
	}
	if _, _, err := server.changeAuthRuleRoles("custom", "missing", true); err == nil {
		t.Fatal("auth-rule assignment accepted an unknown rule")
	}
	if _, _, err := server.changeAuthRuleRoles("denied", "existing", true); err == nil {
		t.Fatal("auth rule accepted a role with a DENY privilege")
	}
	if _, _, err := server.changeAuthRuleRoles("reader", "existing", false); err == nil {
		t.Fatal("auth-rule assignment persistence failure was ignored")
	}
	if !reflect.DeepEqual(server.authRules["existing"].Roles, []string{"reader"}) {
		t.Fatal("failed auth-rule assignment mutation changed roles")
	}
}

func TestAlterAuthRuleDoesNotParseEnabledClauseInsideStringLiteral(t *testing.T) {
	server := &Server{
		usersPath: filepath.Join(t.TempDir(), "auth.json"),
		authRules: map[string]AuthRule{
			"literal": {Name: "literal", Condition: "true", Enabled: true},
		},
	}
	condition := `'contains SET ENABLED false inside' = 'contains SET ENABLED false inside'`
	query := "ALTER AUTH RULE literal SET CONDITION " + condition
	match := alterAuthRuleRE.FindStringSubmatch(query)
	if match == nil {
		t.Fatalf("auth-rule parser rejected valid condition query: %q", query)
	}
	if _, handled, err := server.alterAuthRule(match[1], match[2] != "", match[3]); err != nil || !handled {
		t.Fatalf("ALTER AUTH RULE condition containing clause-like text: handled=%v err=%v", handled, err)
	}
	rule := server.authRules["literal"]
	if !rule.Enabled || rule.Condition != condition || !authRuleMatches(rule, nil) {
		t.Fatalf("ALTER AUTH RULE misparsed a string literal: rule=%#v", rule)
	}
}

func TestUserTagsInvalidInputAndPersistenceRollback(t *testing.T) {
	server := &Server{
		users:     map[string]User{"alice": {Tags: []string{"finance"}}},
		usersPath: filepath.Join(t.TempDir(), "missing", "auth.json"),
	}
	for _, expression := range []string{"", "42", "['finance', 1]", "unsupported(value)"} {
		if _, _, err := server.changeUserTags("alice", "SET", expression, nil); err == nil {
			t.Errorf("invalid user tag expression accepted: %q", expression)
		}
	}
	if _, _, err := server.changeUserTags("alice", "SET", "'new'", nil); err == nil {
		t.Fatal("user-tag persistence failure was ignored")
	}
	if !reflect.DeepEqual(server.users["alice"].Tags, []string{"finance"}) {
		t.Fatalf("failed SET TAGS changed in-memory tags: %#v", server.users["alice"].Tags)
	}
	if _, _, err := server.changeUserTags("missing", "REMOVE ALL", "", nil); err == nil {
		t.Fatal("SET TAGS accepted an unknown user")
	}
	if _, _, err := server.changeUserTags("alice", "UNSUPPORTED", "'new'", nil); err == nil {
		t.Fatal("unknown user-tag operation was accepted")
	}
	for _, value := range []any{nil, 1, []any{"ok", 2}} {
		if _, err := userTagValues(value); err == nil {
			t.Errorf("non-string tag value accepted: %#v", value)
		}
	}
	for _, value := range []any{"one", []string{"one", "two"}, []any{"one", "one"}} {
		if _, err := userTagValues(value); err != nil {
			t.Errorf("valid user tag value rejected: %#v: %v", value, err)
		}
	}
	if got := removeStrings([]string{"one"}, []string{"one"}); got != nil {
		t.Fatalf("removing all individual tags should return nil, got %#v", got)
	}
}

func TestAuthRuleShowEmptyCatalogAndInvalidConditions(t *testing.T) {
	server := &Server{}
	if result := server.showAuthRules(false, false); result.RowCount() != 0 || len(result.Columns) != 4 {
		t.Fatalf("empty SHOW AUTH RULES = %#v", result)
	}
	if result := server.showAuthRules(true, false); result.RowCount() != 0 || len(result.Columns) != 2 {
		t.Fatalf("empty SHOW AUTH RULES AS COMMANDS = %#v", result)
	}
	for _, condition := range []string{"(", "unsupported(value)"} {
		if err := validateAuthRuleCondition(condition); err == nil {
			t.Errorf("invalid auth-rule condition accepted: %q", condition)
		}
	}
	if authRuleMatches(AuthRule{Condition: "("}, nil) {
		t.Fatal("invalid persisted auth-rule condition matched")
	}
	if authRuleMatches(AuthRule{Condition: "1"}, nil) {
		t.Fatal("non-boolean auth-rule condition matched")
	}
	if authRuleMatches(AuthRule{Condition: "1 / 0 = 1"}, nil) {
		t.Fatal("failing auth-rule condition did not fail closed")
	}
}

func TestShowRolesWithAuthRulesReportsAssignmentsAndAuthorization(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"viewer": {Password: "viewer-secret", Roles: []string{"auth_rule_viewer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, query := range []string{
		"CREATE ROLE finance_reader",
		"CREATE ROLE finance_auditor",
		"CREATE AUTH RULE sales SET CONDITION true",
		"CREATE AUTH RULE marketing SET CONDITION true",
		"GRANT ROLE finance_reader TO AUTH RULE sales",
		"GRANT ROLES finance_reader, finance_auditor TO AUTH RULE marketing, sales",
		"CREATE ROLE auth_rule_viewer",
		"GRANT SHOW ROLE ON DBMS TO auth_rule_viewer",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("admin command %q handled=%v err=%v", query, handled, err)
		}
	}

	listed, handled, err := server.executeAdminQueryWithParams(admin, "SHOW POPULATED ROLES WITH AUTH RULES", nil)
	if err != nil || !handled {
		t.Fatalf("SHOW POPULATED ROLES WITH AUTH RULES = %#v handled=%v err=%v", listed, handled, err)
	}
	if !reflect.DeepEqual(listed.Columns, []string{"role", "authRule"}) {
		t.Fatalf("SHOW ROLES WITH AUTH RULES columns = %#v", listed.Columns)
	}
	assignments := map[string]bool{}
	for _, row := range listed.Rows {
		if row[1] != nil {
			assignments[row[0].(string)+":"+row[1].(string)] = true
		}
	}
	for _, assignment := range []string{"finance_reader:sales", "finance_reader:marketing", "finance_auditor:sales", "finance_auditor:marketing"} {
		if !assignments[assignment] {
			t.Errorf("SHOW ROLES WITH AUTH RULES omitted %s: %#v", assignment, listed.Rows)
		}
	}
	commands, handled, err := server.executeAdminQueryWithParams(admin, "SHOW ROLES WITH AUTH RULES AS COMMANDS", nil)
	if err != nil || !handled || len(commands.Rows) != 4 {
		t.Fatalf("SHOW ROLES WITH AUTH RULES AS COMMANDS = %#v handled=%v err=%v", commands, handled, err)
	}
	commandSet := map[string]bool{}
	for _, row := range commands.Rows {
		commandSet[row[0].(string)] = true
	}
	if !commandSet["GRANT ROLE finance_reader TO AUTH RULE sales"] || !commandSet["GRANT ROLE finance_auditor TO AUTH RULE marketing"] {
		t.Fatalf("SHOW ROLES WITH AUTH RULES commands = %#v", commands.Rows)
	}
	pipeline, handled, err := server.executeAdminQueryWithParams(admin, "SHOW POPULATED ROLES WITH AUTH RULES YIELD role, authRule WHERE authRule = 'sales' RETURN role ORDER BY role", nil)
	if err != nil || !handled || !reflect.DeepEqual(pipeline.Rows, [][]any{{"finance_auditor"}, {"finance_reader"}}) {
		t.Fatalf("SHOW ROLES WITH AUTH RULES pipeline = %#v handled=%v err=%v", pipeline, handled, err)
	}

	viewer := &connState{principal: "viewer", roles: []string{"auth_rule_viewer"}, database: "neo4j"}
	query := "SHOW ROLES WITH AUTH RULES"
	if err := server.authorizeQuery(viewer, query); err == nil {
		t.Fatal("SHOW ROLES WITH AUTH RULES succeeded without SHOW AUTH RULE")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT SHOW AUTH RULE ON DBMS TO auth_rule_viewer", nil); !handled || err != nil {
		t.Fatalf("grant SHOW AUTH RULE: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(viewer, query); err != nil {
		t.Fatalf("SHOW ROLES WITH AUTH RULES rejected SHOW ROLE and SHOW AUTH RULE: %v", err)
	}
}

func TestShowAuthRulePrivilegesProjectsRolesAndRequiresBothPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin":   {Password: "admin-secret", Roles: []string{"admin"}},
		"auditor": {Password: "auditor-secret", Roles: []string{"privilege_viewer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, query := range []string{
		"CREATE ROLE scoped_reader",
		"GRANT READ ON GRAPH * TO scoped_reader",
		"CREATE AUTH RULE sales SET CONDITION 'sales' IN abac.native.user_tags()",
		"GRANT ROLE scoped_reader TO AUTH RULE sales",
		"CREATE ROLE privilege_viewer",
		"GRANT SHOW PRIVILEGE ON DBMS TO privilege_viewer",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("admin command %q handled=%v err=%v", query, handled, err)
		}
	}
	query := "SHOW AUTH RULE sales PRIVILEGES"
	auditor := &connState{principal: "auditor", roles: []string{"privilege_viewer"}, database: "neo4j"}
	if err := server.authorizeQuery(auditor, query); err == nil {
		t.Fatal("SHOW AUTH RULE PRIVILEGES succeeded with SHOW PRIVILEGE but without SHOW AUTH RULE")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT SHOW AUTH RULE ON DBMS TO privilege_viewer", nil); !handled || err != nil {
		t.Fatalf("grant SHOW AUTH RULE handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(auditor, query); err != nil {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES rejected both required privileges: %v", err)
	}
	plain, handled, err := server.executeAdminQueryWithParams(admin, query, nil)
	if err != nil || !handled || len(plain.Rows) != 2 || len(plain.Columns) != 8 {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES = %#v handled=%v err=%v", plain, handled, err)
	}
	if plain.Rows[0][0] != "GRANTED" || plain.Rows[0][1] != "match" || plain.Rows[0][5] != "scoped_reader" || plain.Rows[0][7] != "sales" {
		t.Fatalf("auth-rule privilege row = %#v", plain.Rows[0])
	}
	commands, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE sales PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || len(commands.Rows) == 0 || !reflect.DeepEqual(commands.Columns, []string{"command", "authRules"}) {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS = %#v handled=%v err=%v", commands, handled, err)
	}
	command, _ := commands.Rows[0][0].(string)
	if !strings.Contains(command, "TO $role") || !reflect.DeepEqual(commands.Rows[0][1], []string{"sales"}) {
		t.Fatalf("auth-rule command row = %#v", commands.Rows[0])
	}
	commandDetails, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE sales PRIVILEGES AS COMMANDS YIELD *", nil)
	wantCommandDetailsColumns := []string{"command", "access", "action", "roles", "immutable", "authRules"}
	if err != nil || !handled || !reflect.DeepEqual(commandDetails.Columns, wantCommandDetailsColumns) {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS YIELD * = %#v handled=%v err=%v", commandDetails, handled, err)
	}
	if len(commandDetails.Rows) == 0 || !reflect.DeepEqual(commandDetails.Rows[0][3], []string{"scoped_reader"}) || !reflect.DeepEqual(commandDetails.Rows[0][5], []string{"sales"}) {
		t.Fatalf("auth-rule command detail row = %#v", commandDetails.Rows)
	}
	commandPipeline, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE sales PRIVILEGES AS COMMANDS YIELD authRules, roles, action RETURN authRules, roles, action", nil)
	if err != nil || !handled || !reflect.DeepEqual(commandPipeline.Rows, [][]any{{[]string{"sales"}, []string{"scoped_reader"}, "match"}, {[]string{"sales"}, []string{"scoped_reader"}, "match"}}) {
		t.Fatalf("auth-rule command pipeline = %#v handled=%v err=%v", commandPipeline, handled, err)
	}
	revoke, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE sales PRIVILEGES AS REVOKE COMMANDS", nil)
	if err != nil || !handled || len(revoke.Rows) != 2 || !strings.Contains(revoke.Rows[0][0].(string), "REVOKE GRANT") {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS REVOKE COMMANDS = %#v handled=%v err=%v", revoke, handled, err)
	}
	pipeline, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE sales PRIVILEGES YIELD authRule, role, action WHERE action = 'match' RETURN authRule, role, action", nil)
	if err != nil || !handled || !reflect.DeepEqual(pipeline.Rows, [][]any{{"sales", "scoped_reader", "match"}, {"sales", "scoped_reader", "match"}}) {
		t.Fatalf("auth-rule privilege pipeline = %#v handled=%v err=%v", pipeline, handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULE missing PRIVILEGES", nil); !handled || err == nil {
		t.Fatalf("missing auth rule query handled=%v err=%v", handled, err)
	}
}

func TestQuotedAuthRuleIdentifiersAndRoleAssignments(t *testing.T) {
	server := &Server{
		users:          map[string]User{"admin": {Roles: []string{"admin"}}},
		rolePrivileges: map[string][]Privilege{"reader": {}},
		authRules:      map[string]AuthRule{},
	}
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string) {
		t.Helper()
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
	}
	run("CREATE AUTH RULE `Sales Rule` SET CONDITION true")
	run("GRANT ROLE reader TO AUTH RULE `Sales Rule`")
	if rule, ok := server.authRules["Sales Rule"]; !ok || !reflect.DeepEqual(rule.Roles, []string{"reader"}) {
		t.Fatalf("quoted auth rule create/assignment = %#v, exists=%v", rule, ok)
	}
	commandView, handled, err := server.executeAdminQueryWithParams(admin, "SHOW AUTH RULES AS COMMANDS", nil)
	if err != nil || !handled || len(commandView.Rows) != 1 || commandView.Rows[0][0] != "CREATE AUTH RULE `Sales Rule` SET CONDITION true SET ENABLED true" {
		t.Fatalf("quoted auth-rule command view = %#v, handled=%v err=%v", commandView, handled, err)
	}
	run("ALTER AUTH RULE `Sales Rule` SET ENABLED FALSE")
	if server.authRules["Sales Rule"].Enabled {
		t.Fatal("ALTER AUTH RULE did not resolve its quoted name")
	}
	run("RENAME AUTH RULE `Sales Rule` TO `Sales``Rule`")
	if _, ok := server.authRules["Sales Rule"]; ok {
		t.Fatal("RENAME AUTH RULE retained the old quoted name")
	}
	if rule, ok := server.authRules["Sales`Rule"]; !ok || !reflect.DeepEqual(rule.Roles, []string{"reader"}) {
		t.Fatalf("escaped-backtick auth rule rename = %#v, exists=%v", rule, ok)
	}
	commandView, handled, err = server.executeAdminQueryWithParams(admin, "SHOW AUTH RULES AS COMMANDS", nil)
	if err != nil || !handled || len(commandView.Rows) != 1 || commandView.Rows[0][0] != "CREATE AUTH RULE `Sales``Rule` SET CONDITION true SET ENABLED false" {
		t.Fatalf("escaped-backtick auth-rule command view = %#v, handled=%v err=%v", commandView, handled, err)
	}
	run("REVOKE ROLE reader FROM AUTH RULE `Sales``Rule`")
	if len(server.authRules["Sales`Rule"].Roles) != 0 {
		t.Fatal("REVOKE ROLE did not resolve the escaped-backtick auth rule name")
	}
	run("DROP AUTH RULE `Sales``Rule`")
	if _, ok := server.authRules["Sales`Rule"]; ok {
		t.Fatal("DROP AUTH RULE retained the escaped-backtick auth rule")
	}
}

func TestAuthRulePrivilegeManagementEnforcesEachLifecycleAction(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"editor": {Password: "editor-secret", Roles: []string{"rule_editor"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	editor := &connState{principal: "editor", roles: []string{"rule_editor"}, database: "neo4j"}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE ROLE rule_editor", nil); !handled || err != nil {
		t.Fatalf("create rule_editor role: handled=%v err=%v", handled, err)
	}
	commands := []string{
		"CREATE AUTH RULE sales SET CONDITION true",
		"ALTER AUTH RULE sales SET ENABLED false",
		"RENAME AUTH RULE sales TO revenue",
		"DROP AUTH RULE revenue",
		"SHOW AUTH RULES",
	}
	for _, command := range commands {
		if err := server.authorizeQuery(editor, command); err == nil {
			t.Errorf("unauthorized auth-rule action succeeded: %s", command)
		}
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT AUTH RULE MANAGEMENT ON DBMS TO rule_editor", nil); !handled || err != nil {
		t.Fatalf("grant AUTH RULE MANAGEMENT: handled=%v err=%v", handled, err)
	}
	for _, command := range commands {
		if err := server.authorizeQuery(editor, command); err != nil {
			t.Errorf("AUTH RULE MANAGEMENT did not authorize %q: %v", command, err)
		}
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "DENY DROP AUTH RULE ON DBMS TO rule_editor", nil); !handled || err != nil {
		t.Fatalf("deny DROP AUTH RULE: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(editor, "DROP AUTH RULE revenue"); err == nil {
		t.Fatal("specific DENY did not override AUTH RULE MANAGEMENT")
	}

	advertised := showSupportedPrivileges()
	for _, action := range []string{"create auth rule", "alter auth rule", "drop auth rule", "rename auth rule", "show auth rule", "auth rule management"} {
		found := false
		for _, row := range advertised.Rows {
			if row[0] == action && row[2] == "dbms" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted %q on DBMS", action)
		}
	}
}

func TestCreateOrReplaceAuthRuleIsAuthorizedAsAdminCommand(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"editor": {Password: "editor-secret", Roles: []string{"rule_editor"}},
	})
	server.authRules = map[string]AuthRule{
		"finance": {Name: "finance", Condition: "true", Enabled: true, Roles: []string{"reader"}},
	}
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	editor := &connState{principal: "editor", roles: []string{"rule_editor"}, database: "neo4j"}
	query := "CREATE OR REPLACE AUTH RULE finance SET CONDITION false SET ENABLED true"
	if err := server.authorizeQuery(editor, query); err == nil {
		t.Fatal("CREATE OR REPLACE AUTH RULE bypassed CREATE AUTH RULE authorization")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE ROLE rule_editor", nil); !handled || err != nil {
		t.Fatalf("create rule_editor role: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT CREATE AUTH RULE ON DBMS TO rule_editor", nil); !handled || err != nil {
		t.Fatalf("grant CREATE AUTH RULE: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(editor, query); err == nil {
		t.Fatal("CREATE AUTH RULE grant alone authorized OR REPLACE without DROP AUTH RULE")
	}
	if rule := server.authRules["finance"]; rule.Condition != "true" || len(rule.Roles) != 1 || rule.Roles[0] != "reader" {
		t.Fatalf("replacement without DROP AUTH RULE changed existing rule: %#v", rule)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT DROP AUTH RULE ON DBMS TO rule_editor", nil); !handled || err != nil {
		t.Fatalf("grant DROP AUTH RULE: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "DENY DROP AUTH RULE ON DBMS TO rule_editor", nil); !handled || err != nil {
		t.Fatalf("deny DROP AUTH RULE: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(editor, query); err == nil {
		t.Fatal("DENY DROP AUTH RULE did not override CREATE and DROP grants for OR REPLACE")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "REVOKE DENY DROP AUTH RULE ON DBMS FROM rule_editor", nil); !handled || err != nil {
		t.Fatalf("revoke DENY DROP AUTH RULE: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(editor, query); err != nil {
		t.Fatalf("CREATE and DROP AUTH RULE grants did not authorize OR REPLACE: %v", err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(editor, query, nil); !handled || err != nil {
		t.Fatalf("execute authorized auth-rule replacement: handled=%v err=%v", handled, err)
	}
	if rule := server.authRules["finance"]; rule.Condition != "false" || !rule.Enabled || len(rule.Roles) != 0 {
		t.Fatalf("CREATE OR REPLACE AUTH RULE did not replace condition and clear roles: %#v", rule)
	}
}

// There are no authorization plugins, so such a rule never applies.
func TestPluginUserTagsInAuthRules(t *testing.T) {
	for condition, want := range map[string]bool{
		"'a' IN abac.plugin.user_tags()":                                     false,
		"NOT 'a' IN abac.plugin.user_tags()":                                 false,
		"'a' IN abac.native.user_tags() OR 'a' IN abac.plugin.user_tags()":   false,
		"'a' IN abac.native.user_tags() AND 'abac.plugin.user_tags()' <> ''": true,
	} {
		rule := AuthRule{Condition: condition}
		if got := authRuleMatchesUserWithProviders(rule, User{Tags: []string{"a"}}, map[string]bool{"native": true, "oidc": true}); got != want {
			t.Errorf("%s: %t, want %t", condition, got, want)
		}
	}
}
