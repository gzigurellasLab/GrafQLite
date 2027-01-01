package boltserver

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// databaseMember is the answer about one database. Its fields are in the
// manual of Neo4j.
type databaseMember struct {
	LastAppliedRaftIndex         uint64   `json:"lastAppliedRaftIndex"`
	VotingMembers                []string `json:"votingMembers"`
	MemberID                     string   `json:"memberId"`
	Leader                       string   `json:"leader,omitempty"`
	MillisSinceLastLeaderMessage *int64   `json:"millisSinceLastLeaderMessage,omitempty"`
	RaftCommandsPerSecond        float64  `json:"raftCommandsPerSecond"`
	Core                         bool     `json:"core"`
	ParticipatingInRaftGroup     bool     `json:"participatingInRaftGroup"`
	// The answer about all databases has another name for the same.
	IsHealthy *bool `json:"isHealthy,omitempty"`
	Healthy   *bool `json:"healthy,omitempty"`
}

type namedMember struct {
	DatabaseName   string         `json:"databaseName"`
	DatabaseUUID   string         `json:"databaseUuid"`
	DatabaseStatus databaseMember `json:"databaseStatus"`
}

// ClusterStatusHandler answers load balancers and those who watch the cluster:
// which server of a cluster takes writes or reads, and how its copies are.
func (s *Server) ClusterStatusHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dbms/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		all := []namedMember{}
		for _, hosted := range s.manager.HostedDatabases() {
			status := s.describeMember(hosted.Member)
			status.Healthy = &hosted.Member.Healthy
			all = append(all, namedMember{hosted.Name, hosted.ID, status})
		}
		writeJSON(w, all)
	})
	mux.HandleFunc("GET /db/{database}/cluster/{question}", func(w http.ResponseWriter, r *http.Request) {
		member, here := s.hostedMember(r.PathValue("database"))
		leads := member.Leader != "" && member.Leader == s.manager.LocalServerID()
		question := r.PathValue("question")
		switch {
		case !here:
			http.NotFound(w, r)
		case question == "writable":
			answerYesOrNo(w, leads)
		case question == "read-only":
			answerYesOrNo(w, !leads)
		case question == "available":
			answerYesOrNo(w, true)
		case question == "status":
			status := s.describeMember(member)
			status.IsHealthy = &member.Healthy
			writeJSON(w, status)
		default:
			http.NotFound(w, r)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !cypher.ClusterStatusNeedsUser() || s.acceptsRequest(r) {
			mux.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="GrafQLite", charset="UTF-8"`)
		http.Error(w, errWrongCredentials.Error(), http.StatusUnauthorized)
	})
}

// acceptsRequest checks the user and the password, or the token, of a request
// as those of a Bolt client.
func (s *Server) acceptsRequest(r *http.Request) bool {
	auth := map[string]any{"scheme": "none"}
	if user, password, given := r.BasicAuth(); given {
		auth = map[string]any{"scheme": "basic", "principal": user, "credentials": password}
	} else if token, given := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); given {
		auth = map[string]any{"scheme": "bearer", "credentials": token}
	}
	return s.authenticateBolt(&connState{}, auth) == nil
}

func (s *Server) hostedMember(name string) (db.RaftMember, bool) {
	name = s.manager.CanonicalName(s.manager.FoldName(name))
	for _, hosted := range s.manager.HostedDatabases() {
		if hosted.Name == name {
			return hosted.Member, true
		}
	}
	return db.RaftMember{}, false
}

func (s *Server) describeMember(member db.RaftMember) databaseMember {
	status := databaseMember{
		LastAppliedRaftIndex: member.Applied, VotingMembers: append([]string{}, member.Voters...),
		MemberID: s.manager.LocalServerID(), Leader: member.Leader, RaftCommandsPerSecond: member.CommandsPerSecond,
		Core: member.Primary, ParticipatingInRaftGroup: member.Votes,
	}
	if member.Primary && member.HeardLeader {
		since := member.SinceLeader.Milliseconds()
		status.MillisSinceLastLeaderMessage = &since
	}
	return status
}

func answerYesOrNo(w http.ResponseWriter, yes bool) {
	w.Header().Set("Content-Type", "text/plain")
	if yes {
		_, _ = w.Write([]byte("true"))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("false"))
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
