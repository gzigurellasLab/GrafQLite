package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/gzigurellasLab/GrafQLite/internal/cluster"
)

// unbindOptions reads the arguments of the two commands for a server that has
// to leave its cluster. It writes the archive, if there shall be one.
func unbindOptions(command string, args []string) (root string, err error) {
	if len(args) == 0 {
		return "", fmt.Errorf("%s needs the directory of a server", command)
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	path := flags.String("archive-path", "", "the file or directory for an archive of the cluster state")
	if err := flags.Parse(args[1:]); err != nil {
		return "", err
	}
	if flags.NArg() != 0 {
		return "", fmt.Errorf("%s: unknown argument %q", command, flags.Arg(0))
	}
	if *path != "" {
		name, err := cluster.ArchiveState(args[0], *path)
		if err != nil {
			return "", fmt.Errorf("archive the cluster state: %w", err)
		}
		fmt.Printf("archive: %s\n", name)
	}
	return args[0], nil
}

func cmdUnbindSystem(args []string) {
	root, err := unbindOptions("unbind-system-db", args)
	if err != nil {
		fatal(err)
	}
	end, err := cluster.UnbindCatalogs(root)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("The system database has left its cluster. Its last change is %d in term %d.\n", end.Index, end.Term)
}

func cmdUnbindServer(args []string) {
	root, err := unbindOptions("unbind-server", args)
	if err != nil {
		fatal(err)
	}
	directory, err := cluster.UnbindServer(root)
	if err != nil {
		fatal(err)
	}
	fmt.Println("The server has left its cluster. At the next start, it is a new server.")
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		fmt.Printf("databases: %s\n", directory)
	}
}
