package cypher

import (
	"reflect"
	"testing"
)

func TestParseRoleMapping(t *testing.T) {
	for text, want := range map[string]map[string][]string{
		"":                                      nil,
		"group1=role1;group2 = role2, role3 ; ": {"group1": {"role1"}, "group2": {"role2", "role3"}},
		"\"cn=a,dc=org\",\"cn=b;c,dc=org\" = reader; \\\n 'cn=a,dc=org'=admin": {"cn=a,dc=org": {"reader", "admin"}, "cn=b;c,dc=org": {"reader"}},
	} {
		if got, err := ParseRoleMapping(text); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, %v", text, got, err)
		}
	}
	for _, text := range []string{"group1", "group1=", "=role1", "cn=a=reader", "group1=role1,,role2"} {
		if got, err := ParseRoleMapping(text); err == nil {
			t.Errorf("%q: %v", text, got)
		}
	}
}
