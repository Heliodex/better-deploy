package main

import (
	"slices"
	"testing"
)

func TestParseInterspersedTerminator(t *testing.T) {
	flags := newFlagSet("test")
	name := flags.String("name", "", "")

	got, err := parseInterspersed(flags, []string{"a", "--name", "x", "--", "-b", "--name=y"})
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"a", "-b", "--name=y"}; !slices.Equal(got, want) || *name != "x" {
		t.Fatalf("positional = %q, name = %q", got, *name)
	}
}
