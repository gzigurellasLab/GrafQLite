package databasecopy

import (
	"errors"
	"fmt"
	"strings"
)

// Property is a property of the nodes with a label, or of the relationships of a
// type.
type Property struct{ Name, Property string }

// Names reads names with commas between them. Backticks are around a name that
// has a comma or a dot.
func Names(text string) ([]string, error) {
	var names []string
	for more := true; more; {
		name, rest, err := readName(text)
		if err != nil {
			return nil, err
		}
		if text, more = strings.CutPrefix(rest, ","); !more && rest != "" {
			return nil, fmt.Errorf("there is %q after the name %s", rest, name)
		}
		names = append(names, name)
	}
	return names, nil
}

// Properties reads a list such as Cat.name,Dog.age.
func Properties(text string) ([]Property, error) {
	var properties []Property
	for more := true; more; {
		name, rest, err := readName(text)
		if err != nil {
			return nil, err
		}
		rest, found := strings.CutPrefix(rest, ".")
		if !found {
			return nil, fmt.Errorf("%s is not of the form label.property", name)
		}
		property, rest, err := readName(rest)
		if err != nil {
			return nil, fmt.Errorf("%s. is not of the form label.property: %w", name, err)
		}
		if text, more = strings.CutPrefix(rest, ","); !more && rest != "" {
			return nil, fmt.Errorf("%s.%s%s is not of the form label.property. Put backticks around names with dots", name, property, rest)
		}
		properties = append(properties, Property{name, property})
	}
	return properties, nil
}

// readName returns the first name of a text, and what is after it.
func readName(text string) (name, rest string, err error) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "`") {
		end := strings.IndexAny(text, ",.")
		if end < 0 {
			end = len(text)
		}
		if name = strings.TrimSpace(text[:end]); name == "" {
			return "", "", errors.New("a name is missing")
		}
		return name, text[end:], nil
	}
	for text = text[1:]; ; {
		before, after, found := strings.Cut(text, "`")
		if !found {
			return "", "", errors.New("a backtick is missing")
		}
		name += before
		if text, found = strings.CutPrefix(after, "`"); !found {
			break
		}
		name += "`" // two of them are one in the name
	}
	rest = strings.TrimSpace(text)
	if name == "" {
		return "", "", errors.New("a name is missing")
	}
	if rest != "" && rest[0] != ',' && rest[0] != '.' {
		return "", "", fmt.Errorf("there is %q after the backtick of %s", rest, name)
	}
	return name, rest, nil
}
