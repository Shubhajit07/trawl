package main

import (
	"flag"
	"strings"
	"testing"
)

// Options must work before, after, and around positional arguments, because
// "trawl find heat --ext mkv" is how people actually type.
func TestParseArgsAllowsFlagsAnywhere(t *testing.T) {
	cases := []struct {
		name           string
		args           []string
		wantPositional []string
		wantExt        string
		wantLimit      int
	}{
		{
			name:           "flags first",
			args:           []string{"-ext", "mkv", "-limit", "5", "heat"},
			wantPositional: []string{"heat"},
			wantExt:        "mkv",
			wantLimit:      5,
		},
		{
			name:           "flags last",
			args:           []string{"heat", "-ext", "mkv", "-limit", "5"},
			wantPositional: []string{"heat"},
			wantExt:        "mkv",
			wantLimit:      5,
		},
		{
			name:           "flags interleaved with several terms",
			args:           []string{"action", "-ext", "mkv", "heat", "-limit", "5"},
			wantPositional: []string{"action", "heat"},
			wantExt:        "mkv",
			wantLimit:      5,
		},
		{
			name:           "no flags at all",
			args:           []string{"action", "heat"},
			wantPositional: []string{"action", "heat"},
			wantExt:        "",
			wantLimit:      0,
		},
		{
			name:           "no arguments at all",
			args:           nil,
			wantPositional: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("find", flag.ContinueOnError)
			fs.SetOutput(discard{})
			ext := fs.String("ext", "", "")
			limit := fs.Int("limit", 0, "")

			positional, err := parseArgs(fs, tc.args)
			if err != nil {
				t.Fatalf("parsing: %v", err)
			}
			if strings.Join(positional, ",") != strings.Join(tc.wantPositional, ",") {
				t.Errorf("positional = %v, want %v", positional, tc.wantPositional)
			}
			if *ext != tc.wantExt {
				t.Errorf("ext = %q, want %q", *ext, tc.wantExt)
			}
			if *limit != tc.wantLimit {
				t.Errorf("limit = %d, want %d", *limit, tc.wantLimit)
			}
		})
	}
}

// A "--" terminator means everything after it is positional, which is how a
// filename beginning with a dash gets searched for.
func TestParseArgsRespectsTerminator(t *testing.T) {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	fs.SetOutput(discard{})
	ext := fs.String("ext", "", "")

	positional, err := parseArgs(fs, []string{"-ext", "mkv", "--", "-weird-name"})
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if *ext != "mkv" {
		t.Errorf("ext = %q, want mkv", *ext)
	}
	if len(positional) != 1 || positional[0] != "-weird-name" {
		t.Errorf("want [-weird-name], got %v", positional)
	}
}

func TestParseArgsReportsUnknownFlag(t *testing.T) {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	fs.SetOutput(discard{})

	if _, err := parseArgs(fs, []string{"heat", "-nope"}); err == nil {
		t.Error("want an error for an unknown flag")
	}
}

func TestDispatchUnknownCommand(t *testing.T) {
	err := dispatch([]string{"frobnicate"})
	if err == nil {
		t.Fatal("want an error for an unknown command")
	}
	if !strings.Contains(err.Error(), "frobnicate") {
		t.Errorf("want the command named in the error, got %v", err)
	}
}

// A leading flag is a common mistake; the message should explain rather than
// claim the flag is a command.
func TestDispatchExplainsLeadingFlag(t *testing.T) {
	err := dispatch([]string{"--db", "/tmp/x.db", "find", "heat"})
	if err == nil {
		t.Fatal("want an error when options precede the command")
	}
	if !strings.Contains(err.Error(), "after the command") {
		t.Errorf("want an explanation of flag placement, got %v", err)
	}
}

func TestDispatchHelpSucceeds(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}} {
		if err := dispatch(args); err != nil {
			t.Errorf("dispatch(%v) = %v, want no error", args, err)
		}
	}
}

// Every command in the table must be reachable and described, since the table is
// also the help text.
func TestCommandTableIsComplete(t *testing.T) {
	seen := make(map[string]bool)
	for _, cmd := range commands() {
		if cmd.name == "" || cmd.summary == "" || cmd.usage == "" || cmd.run == nil {
			t.Errorf("incomplete command entry: %+v", cmd)
		}
		if seen[cmd.name] {
			t.Errorf("duplicate command %q", cmd.name)
		}
		seen[cmd.name] = true

		// findCommand panics on a miss, so this also proves the lookup works.
		if got := findCommand(cmd.name); got.name != cmd.name {
			t.Errorf("findCommand(%q) returned %q", cmd.name, got.name)
		}
	}
}
