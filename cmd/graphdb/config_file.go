package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf8"
)

// readConfiguration reads a file such as neo4j.conf, and returns its settings as
// NAME=VALUE. With commands, a value such as $(cat secret) is what the command
// prints.
func readConfiguration(path string, commands bool) ([]string, error) {
	content, err := os.ReadFile(path) // #nosec G304 -- who starts the server chooses the file
	if err != nil {
		return nil, err
	}
	text := string(content)
	if !utf8.Valid(content) { // Neo4j reads Latin-1
		runes := make([]rune, len(content))
		for i, b := range content {
			runes[i] = rune(b)
		}
		text = string(runes)
	}
	var settings []string
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	first := map[string]int{}
	for i := 0; i < len(lines); i++ {
		line, number := strings.TrimSpace(lines[i]), i+1
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		for continues(line) && i+1 < len(lines) {
			i++
			line = line[:len(line)-1] + strings.TrimSpace(lines[i])
		}
		name, value, found := strings.Cut(strings.ReplaceAll(line, `\\`, `\`), "=")
		if !found {
			return nil, fmt.Errorf("%s, line %d: expected NAME=VALUE", path, number)
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		key := strings.ToLower(name)
		if before := first[key]; before != 0 && key != "server.jvm.additional" {
			return nil, fmt.Errorf("%s, line %d: %s has a value already in line %d", path, number, key, before)
		}
		first[key] = number
		if strings.HasPrefix(value, "$(") && strings.HasSuffix(value, ")") {
			if value, err = outputOf(path, name, value[2:len(value)-1], commands); err != nil {
				return nil, fmt.Errorf("%s, line %d: %w", path, number, err)
			}
		}
		settings = append(settings, name+"="+value)
	}
	return settings, nil
}

// continues reports whether a line ends with a backslash that is not itself
// behind one.
func continues(line string) bool {
	return (len(line)-len(strings.TrimRight(line, `\`)))%2 == 1
}

func outputOf(path, name, command string, allowed bool) (string, error) {
	if !allowed {
		return "", fmt.Errorf("%s has a command, which needs --expand-commands", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&^0o640 != 0 {
		return "", errors.New("others can read the file, so that it cannot have commands: use chmod 640")
	}
	output, err := exec.Command("/bin/sh", "-c", command).Output() // #nosec G204 -- --expand-commands allows it
	if err != nil {
		return "", fmt.Errorf("the command of %s: %w", name, err)
	}
	return strings.TrimSpace(string(output)), nil
}
