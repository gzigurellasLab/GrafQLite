package cluster

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// get asks a server about the cluster over HTTP.
func (s *testServers) get(i int, path, user, password string) (int, string) {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		request.SetBasicAuth(user, password)
	}
	answer := httptest.NewRecorder()
	s.servers[i].ClusterStatusHandler().ServeHTTP(answer, request)
	return answer.Code, answer.Body.String()
}

func TestClusterStatusOverHTTP(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.primaries, s.secondaries = 2, 1
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY WAIT`)
	var roles []string
	type answer struct {
		LastAppliedRaftIndex         int64
		VotingMembers                []string
		MemberID                     string `json:"memberId"`
		Leader                       string
		MillisSinceLastLeaderMessage *int64
		ParticipatingInRaftGroup     bool
		Core, IsHealthy              bool
		RaftCommandsPerSecond        *float64
	}
	waitUntil(t, "roles", func() bool {
		roles = nil
		for i, node := range s.nodes {
			var codes []string
			for _, path := range []string{"writable", "read-only", "available"} {
				code, body := s.get(i, "/db/neo4j/cluster/"+path, "", "")
				if want := map[int]string{200: "true", 404: "false"}[code]; body != want {
					t.Fatalf("%s: %d %q", path, code, body)
				}
				codes = append(codes, body)
			}
			_, text := s.get(i, "/db/neo4j/cluster/status", "", "")
			var status answer
			if err := json.Unmarshal([]byte(text), &status); err != nil {
				t.Fatalf("%v: %s", err, text)
			}
			if status.MemberID != node.self.ID || !status.IsHealthy || status.LastAppliedRaftIndex == 0 || len(status.VotingMembers) != 2 || status.Leader == "" {
				return false
			}
			role := strings.Join(codes, " ")
			if status.Core != status.ParticipatingInRaftGroup || status.Core != (status.MillisSinceLastLeaderMessage != nil) || (status.Leader == status.MemberID) != (codes[0] == "true") {
				t.Errorf("server %d: %s", i, text)
			}
			if status.Core {
				role += " core"
			}
			roles = append(roles, role)
		}
		slices.Sort(roles)
		return slices.Equal(roles, []string{"false true true", "false true true core", "true false true core"})
	})

	hosts := 0
	for i := range s.nodes {
		code, text := s.get(i, "/dbms/cluster/status", "", "")
		var all []struct {
			DatabaseName, DatabaseUUID string
			DatabaseStatus             struct {
				Healthy  bool
				MemberID string `json:"memberId"`
			}
		}
		if err := json.Unmarshal([]byte(text), &all); err != nil || code != 200 {
			t.Fatalf("%d %v: %s", code, err, text)
		}
		var names []string
		for _, one := range all {
			names = append(names, one.DatabaseName)
			if !one.DatabaseStatus.Healthy || one.DatabaseStatus.MemberID != s.nodes[i].self.ID || one.DatabaseUUID == "" {
				t.Errorf("%+v", one)
			}
		}
		code, body := s.get(i, "/db/films/cluster/available", "", "")
		if here := slices.Contains(names, "films"); here {
			hosts++
			if code != 200 || body != "true" {
				t.Errorf("films: %d %s", code, body)
			}
		} else if code != 404 {
			t.Errorf("a server without films: %d", code)
		}
		if !slices.Contains(names, "system") || !slices.Contains(names, "neo4j") {
			t.Errorf("databases: %v", names)
		}
		if code, _ := s.get(i, "/db/nothing/cluster/status", "", ""); code != 404 {
			t.Errorf("unknown database: %d", code)
		}
	}
	if hosts != 1 {
		t.Errorf("films is on %d servers", hosts)
	}
}

func TestClusterStatusNeedsAUser(t *testing.T) {
	s := newTestServers(t, 1, 1)
	s.serveBolt()
	s.startAll()
	waitUntil(t, "user", func() bool {
		code, _ := s.get(0, "/db/system/cluster/available", "neo4j", "password0")
		return code == 200
	})
	for _, path := range []string{"/db/system/cluster/available", "/db/system/cluster/status", "/dbms/cluster/status", "/db/nothing/cluster/status"} {
		if code, body := s.get(0, path, "", ""); code != 401 {
			t.Errorf("%s without a user: %d %s", path, code, body)
		}
		if code, body := s.get(0, path, "neo4j", "wrong"); code != 401 {
			t.Errorf("%s with a wrong password: %d %s", path, code, body)
		}
	}
}
