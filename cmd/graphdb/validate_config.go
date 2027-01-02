package main

import (
	"flag"
	"fmt"
	"os"
)

// invalidConfiguration is the exit status of neo4j-admin for such files.
const invalidConfiguration = 78

// cmdValidateConfig is neo4j-admin server validate-config: it checks a file such
// as neo4j.conf without a server.
func cmdValidateConfig(args []string) {
	flags := flag.NewFlagSet("validate-config", flag.ExitOnError)
	commands := flags.Bool("expand-commands", false, "allow commands such as $(cat secret) as values")
	flags.Bool("verbose", false, "without effect")
	files, err := parseMixed(flags, args)
	if err != nil {
		fatal(err)
	}
	if len(files) != 1 {
		fatal(fmt.Errorf("gql validate-config needs one file"))
	}
	problems, err := useConfiguration(files[0], *commands)
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
	case problems != nil:
		for _, problem := range problems {
			fmt.Fprintln(os.Stderr, problem)
		}
		fmt.Fprintf(os.Stderr, "%s: %s found.\n", files[0], counted(len(problems), "problem"))
	default:
		fmt.Printf("%s: no problems found.\n", files[0])
		return
	}
	os.Exit(invalidConfiguration)
}

func counted(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}
