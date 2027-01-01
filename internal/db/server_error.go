package db

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// refusedOperation is the reason why a command about servers is not possible.
type refusedOperation string

func (e refusedOperation) Error() string { return string(e) }

func refused(format string, arguments ...any) error {
	return refusedOperation(fmt.Sprintf(format, arguments...))
}

// The commands that can be refused, as their statuses name them.
var serverOperations = map[string]string{
	"51N43": "deallocate server(s)",
	"51N44": "drop server",
	"51N45": "cordon server",
	"51N46": "alter server",
	"51N47": "rename server",
	"51N48": "enable server",
}

// describeRefusal turns the reason in err into the error of a command about
// the servers. The status is the one of the command, or 51N41 if it has none.
// Other errors stay.
func describeRefusal(err *error, status string, servers ...string) {
	var reason refusedOperation
	if !errors.As(*err, &reason) {
		return
	}
	text := string(reason) + "."
	cause := gqlstatus.New("51N41", text)
	switch status {
	case "51N41":
		*err = NewCommandError(argumentError, text, cause)
		return
	case "51N54":
		described := gqlstatus.New(status, text)
		*err = NewCommandError(argumentError, described.Message, described)
		return
	}
	names := make([]string, len(servers))
	for i, name := range servers {
		names[i] = "'" + name + "'"
	}
	list := strings.Join(names, ", ")
	described := gqlstatus.New(status, list)
	described.Cause = cause
	*err = NewCommandError(argumentError, fmt.Sprintf("Could not %s %s. %s", serverOperations[status], list, text), described)
}

// CheckServer returns the error of a command about a server that does not
// exist, or that has wrong options.
func (m *Manager) CheckServer(verb, selector string, options map[string]any) (err error) {
	for status, operation := range serverOperations {
		if operation == strings.ToLower(verb)+" server" {
			defer describeRefusal(&err, status, selector)
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	return applyServerOptions(&next.Servers[index], options)
}
