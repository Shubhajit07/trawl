// Command trawl indexes filesystems — local disks, NAS shares, external drives —
// and searches them by name, including while they are unplugged.
//
// This file does one thing: work out which subcommand was asked for and hand it
// its arguments. Each subcommand lives in its own file and owns its own flags.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/mattn/go-isatty"

	"trawl/internal/store"
)

// errNoResults makes a search that found nothing exit non-zero, so trawl can be
// used in shell conditionals the way grep is. It is not printed.
var errNoResults = errors.New("no results")

// command is one subcommand.
type command struct {
	name    string
	summary string
	usage   string
	run     func(args []string) error
}

func commands() []command {
	return []command{
		{
			name:    "add",
			summary: "register a directory or share as a volume",
			usage:   "trawl add <path> --label <name> [--kind local|nfs|smb|other]",
			run:     runAdd,
		},
		{
			name:    "index",
			summary: "scan volumes and bring the index up to date",
			usage:   "trawl index [label...] [--workers n] [--deep] [--exclude pattern]",
			run:     runIndex,
		},
		{
			name:    "find",
			summary: "search indexed names",
			usage:   "trawl find <query...> [--volume label] [--ext mkv] [--bigger 1G]",
			run:     runFind,
		},
		{
			name:    "volumes",
			summary: "list volumes and whether they are reachable",
			usage:   "trawl volumes",
			run:     runVolumes,
		},
		{
			name:    "remove",
			summary: "forget a volume and everything indexed from it",
			usage:   "trawl remove <label>",
			run:     runRemove,
		},
		{
			name:    "stat",
			summary: "show what the index contains",
			usage:   "trawl stat [--volume label] [--extensions n]",
			run:     runStat,
		},
		{
			name:    "dupes",
			summary: "find files with identical contents",
			usage:   "trawl dupes [--volume label] [--min-size 1M] [--quick]",
			run:     runDupes,
		},
		{
			name:    "doctor",
			summary: "measure how a share behaves before indexing it",
			usage:   "trawl doctor <path>",
			run:     runDoctor,
		},
		{
			name:    "compact",
			summary: "rebuild the search index and reclaim disk space",
			usage:   "trawl compact",
			run:     runCompact,
		},
		{
			name:    "merge",
			summary: "merge another machine's index into this one",
			usage:   "trawl merge <path-to-index.db>",
			run:     runMerge,
		},
	}
}

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		if !errors.Is(err, errNoResults) {
			fmt.Fprintf(os.Stderr, "trawl: %v\n", err)
		}
		os.Exit(1)
	}
}

// dispatch finds the named subcommand and runs it.
func dispatch(args []string) error {
	if len(args) == 0 {
		printUsage(os.Stdout)
		return nil
	}

	name := args[0]
	switch name {
	case "-h", "--help", "help":
		printUsage(os.Stdout)
		return nil
	}

	for _, cmd := range commands() {
		if cmd.name == name {
			return cmd.run(args[1:])
		}
	}

	// Options belong after the command, which is easy to get wrong. Say so rather
	// than reporting the flag as an unknown command.
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("options go after the command, as in 'trawl find %s ...'", name)
	}

	printUsage(os.Stderr)
	return fmt.Errorf("unknown command %q", name)
}

func printUsage(out io.Writer) {
	fmt.Fprint(out, `trawl indexes filesystems and searches them by name.

usage: trawl <command> [arguments]

commands:
`)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, cmd := range commands() {
		fmt.Fprintf(w, "  %s\t%s\n", cmd.name, cmd.summary)
	}
	w.Flush()

	fmt.Fprint(out, `
Run 'trawl <command> --help' for a command's options.

getting started:
  trawl doctor /Volumes/media          check the share before indexing it
  trawl add /Volumes/media --label media --kind smb
  trawl index                          scan every volume
  trawl find heat                      search
`)
}

// indexPathEnv names an environment variable that overrides where the index
// lives. It saves passing --db to every command when working with more than one
// index, which is mostly what tests and merges do.
const indexPathEnv = "TRAWL_DB"

// openIndex opens the index at path, falling back to $TRAWL_DB and then to the
// default per-user location.
func openIndex(path string) (*store.Store, error) {
	if path == "" {
		path = os.Getenv(indexPathEnv)
	}
	if path == "" {
		var err error
		if path, err = store.DefaultPath(); err != nil {
			return nil, err
		}
	}
	return store.Open(path)
}

// resolveIndexPath reports which index a command will use, for messages that
// need to name it.
func resolveIndexPath(path string) string {
	if path == "" {
		path = os.Getenv(indexPathEnv)
	}
	if path == "" {
		if defaultPath, err := store.DefaultPath(); err == nil {
			path = defaultPath
		}
	}
	return path
}

// newFlagSet builds a flag set for a subcommand, wired to the command's usage
// line, and returns a pointer to the shared --db value.
//
// Every subcommand takes --db rather than trawl taking it globally, because
// stdlib flag parsing stops at the first non-flag argument. Repeating one flag
// definition is a smaller cost than hand-rolling a global argument parser.
func newFlagSet(cmd command) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(cmd.name, flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: %s\n\n%s\n\noptions:\n", cmd.usage, cmd.summary)
		fs.PrintDefaults()
	}
	dbPath := fs.String("db", "", "path to the index (default: per-user config directory)")
	return fs, dbPath
}

// parseArgs parses flags that may appear before or after positional arguments,
// and returns the positional ones.
//
// Go's flag package stops parsing at the first argument that is not a flag,
// which would make "trawl find heat --ext mkv" quietly treat "--ext" and "mkv"
// as part of the search text. Since that is exactly how people type, this
// resumes parsing after each positional argument until the arguments run out.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		remaining := fs.Args()
		if len(remaining) == 0 {
			return positional, nil
		}
		positional = append(positional, remaining[0])
		args = remaining[1:]
	}
}

// findCommand returns the command with this name. It is only ever called with
// names defined above, so a miss is a programming error.
func findCommand(name string) command {
	for _, cmd := range commands() {
		if cmd.name == name {
			return cmd
		}
	}
	panic("no such command: " + name)
}

// isTerminal reports whether standard output is a terminal rather than a file or
// a pipe.
//
// Progress that redraws a line in place is only meaningful on a terminal;
// anywhere else the carriage returns and clear-line escapes become garbage in a
// log.
//
// go-isatty is used rather than checking os.ModeCharDevice by hand because of the
// second call below: terminals like mintty and git-bash on Windows are backed by
// pipes, so a character-device test would report them as non-interactive and
// silently drop progress output for every Windows user not using cmd.exe. The
// library is already linked in as a dependency of the SQLite driver.
func isTerminal() bool {
	fd := os.Stdout.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

// newTabWriter returns the aligned-column writer used for every table trawl
// prints.
func newTabWriter(out io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
}
