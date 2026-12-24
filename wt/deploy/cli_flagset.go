package main

import (
	"flag"
	"io"
)

// newFlagSet returns a command flag set that leaves usage to `wt help` instead of printing Go's default flag listing.
func newFlagSet(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)

	flags.SetOutput(io.Discard)

	flags.Usage = func() {}

	return flags
}

// parseInterspersed parses flags on either side of the positional arguments, which it returns in order. The flag package alone stops at the first positional.
func parseInterspersed(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string

	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}

		if flags.NArg() == 0 {
			return positional, nil
		}

		// Everything after a -- terminator is positional, even when it starts with a dash.
		if parsed := len(args) - flags.NArg(); parsed > 0 && args[parsed-1] == "--" {
			return append(positional, flags.Args()...), nil
		}

		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
}
