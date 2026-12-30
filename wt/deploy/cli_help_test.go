package main

import (
	"strings"
	"testing"
)

func TestHelpFlagVariants(t *testing.T) {
	for _, arg := range []string{"-h", "-help", "--help"} {
		if !isHelpFlag(arg) {
			t.Errorf("%q is not a help flag", arg)
		}

		if got := strings.Join(helpTarget("jobs", []string{"ticker", "enqueue", arg}), " "); got != "jobs enqueue" {
			t.Errorf("%s help target = %q", arg, got)
		}

		if got := withoutHelpFlags([]string{"jobs", arg}); len(got) != 1 || got[0] != "jobs" {
			t.Errorf("%s was not dropped from the help topic: %v", arg, got)
		}
	}
}

func TestHelpRejectsUnknownTopics(t *testing.T) {
	if err := writeHelp(new(strings.Builder), []string{"nope"}); err == nil {
		t.Error("unknown command was accepted")
	}

	if err := writeHelp(new(strings.Builder), []string{"jobs", "nope"}); err == nil {
		t.Error("unknown subcommand was accepted")
	}
}

func TestHelpTargetFindsSubcommandBeforeHelpFlag(t *testing.T) {
	if got := strings.Join(helpTarget("jobs", []string{"ticker", "enqueue", "--help"}), " "); got != "jobs enqueue" {
		t.Errorf("jobs target = %q", got)
	}

	if got := strings.Join(helpTarget("backup", []string{"restore", "notes", "-h"}), " "); got != "backup restore" {
		t.Errorf("backup target = %q", got)
	}

	if got := strings.Join(helpTarget("deploy", []string{"--help"}), " "); got != "deploy" {
		t.Errorf("deploy target = %q", got)
	}
}

// helpOutput renders help for one topic.
func helpOutput(t *testing.T, args ...string) string {
	t.Helper()

	var out strings.Builder

	if err := writeHelp(&out, args); err != nil {
		t.Fatalf("help %v: %v", args, err)
	}

	return out.String()
}

func TestHelpCoversEveryCommandAndSubcommand(t *testing.T) {
	for _, command := range helpCommands {
		out := helpOutput(t, command.name)

		for _, fragment := range []string{"wt " + command.name, "usage:", command.summary} {
			if !strings.Contains(out, fragment) {
				t.Errorf("help for %s missing %q:\n%s", command.name, fragment, out)
			}
		}

		for _, sub := range command.subs {
			out := helpOutput(t, command.name, sub.name)

			for _, fragment := range []string{"wt " + command.name + " " + sub.name, "usage:", sub.summary} {
				if !strings.Contains(out, fragment) {
					t.Errorf("help for %s %s missing %q:\n%s", command.name, sub.name, fragment, out)
				}
			}
		}
	}
}

func TestHelpIndexListsCommands(t *testing.T) {
	out := helpOutput(t)

	for _, command := range helpCommands {
		if !strings.Contains(out, command.name) || !strings.Contains(out, command.summary) {
			t.Errorf("index missing %s: %s", command.name, command.summary)
		}
	}

	if !strings.Contains(out, "wt help <command>") {
		t.Errorf("index does not point at per-command help:\n%s", out)
	}
}

func TestHelpShowsClientFlagsOnlyForRemoteCommands(t *testing.T) {
	if out := helpOutput(t, "logs"); !strings.Contains(out, "global flags") {
		t.Errorf("logs help has no global flags:\n%s", out)
	}

	if out := helpOutput(t, "new"); strings.Contains(out, "global flags") {
		t.Errorf("new help should not list client flags:\n%s", out)
	}
}

func TestHelpShowsFlagsAndExamples(t *testing.T) {
	tests := []struct {
		args, fragments []string
	}{
		{
			args: []string{"logs"},
			fragments: []string{"--follow", "--tail N", "wt logs notes --follow"},
		},
		{
			args: []string{"deploy"},
			fragments: []string{
				"--profile NAME",
				"--app-domain DOMAIN",
				"--skip-route-check",
				"--app-host HOST",
				"wt deploy --dir",
			},
		},
		{
			args: []string{"jobs", "enqueue"},
			fragments: []string{"--max-attempts N", "--idempotency-key KEY", "wt jobs ticker enqueue"},
		},
		{
			args: []string{"secrets", "set"},
			fragments: []string{"--file PATH", "stdin"},
		},
		{
			args: []string{"build"},
			fragments: []string{"--out FILE", "wt bundle [flags]"},
		},
		{
			args: []string{"auth", "login"},
			fragments: []string{"--profile NAME", "--app-domain DOMAIN", "wt auth login --profile remote"},
		},
		{
			args: []string{"auth"},
			fragments: []string{"use", "Profiles keep local and remote hosts"},
		},
	}

	for _, test := range tests {
		out := helpOutput(t, test.args...)

		for _, fragment := range test.fragments {
			if !strings.Contains(out, fragment) {
				t.Errorf("help %v missing %q:\n%s", test.args, fragment, out)
			}
		}
	}
}
