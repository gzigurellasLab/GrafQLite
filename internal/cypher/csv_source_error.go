package cypher

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// CSVSourceError is the error for a LOAD CSV source that cannot be read.
type CSVSourceError struct {
	source, message string
	cause           error
}

func (e *CSVSourceError) Error() string { return "cypher: " + e.message }
func (e *CSVSourceError) Unwrap() error { return e.cause }
func (e *CSVSourceError) GQLStatus() *gqlstatus.Status {
	return gqlstatus.New("22000").Because("22N43", e.source)
}

// csvSourceError explains why a source cannot be read. Unlike Neo4j, it also
// has the cause.
func csvSourceError(source string, cause error) error {
	if errors.As(cause, new(*CSVError)) || errors.As(cause, new(*memlimit.Error)) {
		return cause
	}
	message := invalidCSVSource(source)
	if message == "" {
		message = fmt.Sprintf("Cannot load from URL '%s': Couldn't load the external resource at: %s (%s)",
			source, source, strings.TrimPrefix(cause.Error(), "cypher: "))
	}
	return &CSVSourceError{source, message, cause}
}

// invalidCSVSource says what is wrong with the URL itself, if anything is.
func invalidCSVSource(source string) string {
	if source == "" {
		return "Invalid URL '': no protocol: "
	}
	parsed, err := url.Parse(source)
	if err != nil || len(parsed.Scheme) < 2 { // a path, also C:\ of Windows
		return ""
	}
	switch parsed.Scheme {
	case "http", "https", "ftp":
		if parsed.Host == "" {
			return fmt.Sprintf("Invalid URL '%s': Expected authority at index %d: %s", source, len(parsed.Scheme+"://"), source)
		}
	case "file":
		if parsed.Opaque != "" {
			return fmt.Sprintf("Cannot load from URL '%s': URI is not hierarchical", source)
		}
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return fmt.Sprintf("Cannot load from URL '%s': file URL may not contain an authority section (i.e. it should be 'file:///')", source)
		}
	default:
		return fmt.Sprintf("Invalid URL '%s': unknown protocol: %s", source, parsed.Scheme)
	}
	return ""
}

const wideFieldTerminator = "CSV field terminator can only be one character wide"

func errWideFieldTerminator(at sourceOffset) error {
	return errorAt(at, "42I05", nil, wideFieldTerminator)
}
