package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// withArgumentFiles replaces each @FILE by the arguments in this file, as the
// commands of Neo4j do. @@ stands for a @ that is part of an argument. If there
// is no such file, the argument stays.
func withArgumentFiles(arguments []string) ([]string, error) {
	return expandArguments(arguments, nil)
}

func expandArguments(arguments, within []string) ([]string, error) {
	var all []string
	for _, argument := range arguments {
		path, isFile := strings.CutPrefix(argument, "@")
		if !isFile || strings.HasPrefix(path, "@") {
			all = append(all, path)
			continue
		}
		content, err := os.ReadFile(path) // #nosec G304 -- who runs the command chooses the file
		if errors.Is(err, os.ErrNotExist) {
			all = append(all, argument)
			continue
		}
		if err != nil {
			return nil, err
		}
		if slices.Contains(within, path) {
			return nil, fmt.Errorf("the file of arguments %s names itself", path)
		}
		inside, err := splitArguments(string(content))
		if err == nil {
			inside, err = expandArguments(inside, append(slices.Clone(within), path))
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		all = append(all, inside...)
	}
	return all, nil
}

// splitArguments returns the arguments in a text. There are spaces or line ends
// between them, and quotes around those that have such characters. A backslash
// has a meaning only inside quotes, and # starts a comment.
func splitArguments(text string) ([]string, error) {
	var all []string
	var current strings.Builder
	begun := false
	end := func() {
		if begun {
			all = append(all, current.String())
		}
		current.Reset()
		begun = false
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case ' ', '\t', '\n', '\r', '\f':
			end()
		case '#':
			end()
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case '"', '\'':
			value, length, err := quotedArgument(text[i:])
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(current.String(), "=") {
				end()
			}
			current.WriteString(value)
			begun = true
			i += length - 1
			end()
		default:
			current.WriteByte(c)
			begun = true
		}
	}
	end()
	return all, nil
}

// quotedArgument reads a text in quotes, and returns its length with them.
func quotedArgument(text string) (value string, length int, err error) {
	var out strings.Builder
	for i := 1; i < len(text); i++ {
		switch c := text[i]; {
		case c == text[0]:
			return out.String(), i + 1, nil
		case c == '\\' && i+1 < len(text):
			i++
			if special := strings.IndexByte("tnrfb", text[i]); special >= 0 {
				out.WriteByte("\t\n\r\f\b"[special])
			} else {
				out.WriteByte(text[i])
			}
		default:
			out.WriteByte(c)
		}
	}
	return "", 0, errors.New("a quote has no end")
}
