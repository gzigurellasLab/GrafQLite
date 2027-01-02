package cypher

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// policySettings is what the settings of routing policies begin with. The rest
// is the name of the policy.
const policySettings = "dbms.routing.load_balancing.config.server_policies."

const defaultPolicy = "default"

// builtinPolicies are those that Neo4j has without any setting.
var builtinPolicies = map[string]string{
	"builtin_default":            "roles(follower,secondary); roles(writer); halt()",
	"builtin_all":                "all()",
	"builtin_add_writer":         "roles(writer,secondary)->notEmptyRoles(secondary); roles(writer,follower); halt()",
	"builtin_prefer_secondaries": "roles(secondary); roles(follower); roles(writer); halt()",
}

var aRoutingPolicy = validValues{"Rules that are separated by semicolons. A rule has filters that are separated by ->: tags(...), roles(...), min(...), all() and halt().",
	func(value string) bool { _, err := ParseRoutingPolicy(value); return err == nil }}

// RoutingPolicy chooses the servers from which clients read.
type RoutingPolicy struct {
	rules [][]routingFilter
}

type routingFilter struct {
	name   string
	values []string
	least  int
}

// RoutingCandidate is a server with a copy of a database.
type RoutingCandidate struct {
	Address string
	Role    string // writer, follower or secondary
	Tags    []string
}

var routingFilterRE = regexp.MustCompile(`(?s)^\s*([A-Za-z]+)\s*\(([^()]*)\)\s*$`)

var routingPolicyRE = regexp.MustCompile(`^` + regexp.QuoteMeta(policySettings) + `\w+$`)

// addSetting makes a setting known whose name has one of a policy, a database, or
// an identity provider.
func addSetting(name string) {
	database, ofDatabase := strings.CutPrefix(name, leaderTagSetting+".")
	switch {
	case settingNamed(name) != nil:
	case routingPolicyRE.MatchString(name):
		settings = append(settings, setting{name: name, value: "all()", valid: aRoutingPolicy, used: true,
			description: "From which servers of a cluster the clients read that ask for this policy. The one named default is for the others."})
	case singleSignOnRE.MatchString(name):
		if provider := strings.ToLower(singleSignOnRE.FindStringSubmatch(name)[1]); settingNamed(singleSignOnSettings+provider+".audience") == nil {
			settings = append(settings, singleSignOnSettingsOf(provider)...)
		}
	case ofDatabase && database != "":
		settings = append(settings, setting{name: name, valid: aText, used: true,
			description: "The tag of the servers that should take the writes of this database, before all others."})
	}
}

// ParseRoutingPolicy reads the rules of a policy.
func ParseRoutingPolicy(text string) (*RoutingPolicy, error) {
	policy := &RoutingPolicy{}
	text = strings.ReplaceAll(text, "\\\n", " ")
	for rule := range strings.SplitSeq(text, ";") {
		if strings.TrimSpace(rule) == "" {
			continue
		}
		var filters []routingFilter
		for part := range strings.SplitSeq(rule, "->") {
			match := routingFilterRE.FindStringSubmatch(part)
			if match == nil {
				return nil, fmt.Errorf("%q is not a filter", strings.TrimSpace(part))
			}
			filter := routingFilter{name: strings.ToLower(match[1])}
			if strings.TrimSpace(match[2]) != "" {
				for value := range strings.SplitSeq(match[2], ",") {
					filter.values = append(filter.values, strings.ToLower(strings.TrimSpace(value)))
				}
			}
			if err := filter.check(); err != nil {
				return nil, err
			}
			filters = append(filters, filter)
		}
		policy.rules = append(policy.rules, filters)
	}
	if len(policy.rules) == 0 {
		return nil, errors.New("there is no rule")
	}
	return policy, nil
}

func (f *routingFilter) check() error {
	valid := false
	switch f.name {
	case "groups":
		f.name = "tags" // the old name
		fallthrough
	case "tags":
		valid = len(f.values) != 0 && !slices.Contains(f.values, "")
	case "roles", "notemptyroles":
		valid = len(f.values) != 0 && !slices.ContainsFunc(f.values, func(role string) bool {
			return role != "writer" && role != "follower" && role != "secondary"
		})
	case "min":
		if len(f.values) == 1 {
			var err error
			f.least, err = strconv.Atoi(f.values[0])
			valid = err == nil && f.least > 0
		}
	case "all", "halt":
		valid = len(f.values) == 0
	default:
		return fmt.Errorf("there is no filter %s()", f.name)
	}
	if !valid {
		return fmt.Errorf("%s(%s) has wrong values", f.name, strings.Join(f.values, ", "))
	}
	return nil
}

// Choose returns what the first rule leaves that leaves something. Without
// halt(), all servers are the last choice.
func (p *RoutingPolicy) Choose(candidates []RoutingCandidate) []RoutingCandidate {
	for _, rule := range p.rules {
		left := candidates
		for _, filter := range rule {
			if filter.name == "halt" {
				return nil
			}
			left = filter.choose(left)
		}
		if len(left) != 0 {
			return left
		}
	}
	return candidates
}

func (f *routingFilter) choose(candidates []RoutingCandidate) []RoutingCandidate {
	keep := func(wanted func(RoutingCandidate) bool) []RoutingCandidate {
		return slices.DeleteFunc(slices.Clone(candidates), func(one RoutingCandidate) bool { return !wanted(one) })
	}
	switch f.name {
	case "tags":
		return keep(func(one RoutingCandidate) bool {
			return slices.ContainsFunc(one.Tags, func(tag string) bool { return slices.Contains(f.values, strings.ToLower(tag)) })
		})
	case "roles":
		return keep(func(one RoutingCandidate) bool { return slices.Contains(f.values, one.Role) })
	case "notemptyroles": // all of them, if one has such a role
		if !slices.ContainsFunc(candidates, func(one RoutingCandidate) bool { return slices.Contains(f.values, one.Role) }) {
			return nil
		}
	case "min":
		if len(candidates) < f.least {
			return nil
		}
	}
	return candidates
}

// RoutingPolicyNamed returns the policy that a client asks for. Without a name,
// it is the default one, or nil if no setting changes that.
func RoutingPolicyNamed(name string) (*RoutingPolicy, error) {
	rules, known := builtinPolicies[name]
	if name == "" {
		name = defaultPolicy
	}
	if setting := settingNamed(policySettings + name); setting != nil {
		rules, known = setting.atStartup(), true
	}
	if !known && name == defaultPolicy {
		return nil, nil
	}
	if !known {
		return nil, fmt.Errorf("there is no routing policy named %q", name)
	}
	return ParseRoutingPolicy(rules)
}
