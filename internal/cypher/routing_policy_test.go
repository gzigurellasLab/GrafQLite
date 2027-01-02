package cypher

import (
	"strings"
	"testing"
)

func TestRoutingPolicies(t *testing.T) {
	servers := []RoutingCandidate{
		{"a", "writer", []string{"north1", "north"}},
		{"b", "follower", []string{"north1", "north"}},
		{"c", "follower", []string{"North2", "north"}},
		{"d", "secondary", []string{"south"}},
	}
	for _, test := range []struct{ policy, want string }{
		{"all()", "a b c d"},
		{"tags(north1)->min(2); halt();", "a b"},
		{"tags(north1)->min(3); halt();", ""},
		{"tags(north1)->min(3);", "a b c d"},
		{"tags(north2)", "c"},
		{"groups( NORTH2 , south )", "c d"},
		{"tags(north)->tags(north2)", "c"},
		{"tags(north1,north2)->min(4);\\\ntags(north);\\\nall();", "a b c"},
		{"tags(east); roles(secondary); halt()", "d"},
		{"roles(follower,secondary)", "b c d"},
		{builtinPolicies["builtin_add_writer"], "a d"},
		{"tags(north)->notEmptyRoles(secondary); tags(north)->roles(writer)", "a"},
		{"roles(writer) -> tags(south); tags(south)", "d"},
	} {
		policy, err := ParseRoutingPolicy(test.policy)
		if err != nil {
			t.Errorf("%s: %v", test.policy, err)
			continue
		}
		var chosen []string
		for _, one := range policy.Choose(servers) {
			chosen = append(chosen, one.Address)
		}
		if got := strings.Join(chosen, " "); got != test.want {
			t.Errorf("%s: got %q, want %q", test.policy, got, test.want)
		}
	}
	for _, wrong := range []string{"", ";", "tags()", "tags(a", "min()", "min(0)", "min(x)", "min(1,2)", "roles(leader)", "all(a)", "halt(1)", "near(a)", "tags(a)->", "tags(a) tags(b)", "tags(a,)"} {
		if _, err := ParseRoutingPolicy(wrong); err == nil {
			t.Errorf("%q is a policy", wrong)
		}
	}
}
