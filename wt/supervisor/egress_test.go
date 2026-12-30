package main

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type fakeRunner struct {
	commands [][]string
	fail func(args []string) error
}

func containsCommand(commands []string, want string) bool {
	return slices.Contains(commands, want)
}

func (r *fakeRunner) joined() []string {
	out := make([]string, len(r.commands))

	for i, args := range r.commands {
		out[i] = strings.Join(args, " ")
	}

	return out
}

func (r *fakeRunner) run(args ...string) error {
	r.commands = append(r.commands, append([]string(nil), args...))

	if r.fail != nil {
		return r.fail(args)
	}

	return nil
}

func TestEgressAdoptKeepsOldChainOnFailure(t *testing.T) {
	runner := &fakeRunner{
		fail: func(args []string) error {
			if args[1] == "-A" {
				return errors.New("iptables: unavailable")
			}

			return nil
		},
	}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.adopt([]egressLaunch{
		{
			app: "demo",
			id: "demo-1",
			uid: 20_001,
			port: 8_081,
		},
	}); err == nil {
		t.Fatal("expected an error when the rules cannot be rebuilt")
	}

	if commands := runner.joined(); containsCommand(commands, "-w -D OUTPUT -j WT-EGRESS-OLD") {
		t.Errorf("the old chain was unhooked after a failure: %v", commands)
	}
}

func TestEgressAdoptNeverUnfiltersAdoptedApps(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.adopt([]egressLaunch{
		{
			app: "demo",
			id: "demo-1",
			uid: 20_001,
			port: 8_081,
		},
		{
			app: "gone",
			id: "gone-1",
			uid: 20_002,
			rejectAll: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	commands := runner.joined()
	if containsCommand(commands, "-w -F WT-EGRESS") {
		t.Errorf("the live chain was flushed: %v", commands)
	}

	last := -1

	for _, want := range []string{
		"-w -E WT-EGRESS WT-EGRESS-OLD",
		"-w -N WT-EGRESS",
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -j REJECT",
		"-w -A WT-EGRESS -m owner --uid-owner 20002 -j REJECT",
		"-w -I OUTPUT -j WT-EGRESS",
		"-w -D OUTPUT -j WT-EGRESS-OLD",
	} {
		index := slices.Index(commands, want)
		if index <= last {
			t.Fatalf("%q at %d, want it after %d in %v", want, index, last, commands)
		}

		last = index
	}

	runner.commands = nil

	if err := manager.add("other", "other-1", 20_003, 8_082); err != nil {
		t.Fatal(err)
	}

	if commands := runner.joined(); containsCommand(commands, "-w -F WT-EGRESS") {
		t.Errorf("the next launch flushed the adopted rules: %v", commands)
	}
}

func TestEgressAllowsConfiguredIPv6CIDR(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.add("demo", "demo-1", 20_001, 8_081, egressRule{
		CIDR: "203.0.113.0/24",
		Port: 443,
	}, egressRule{
		CIDR: "2001:db8::/32",
		Port: 8_443,
	}); err != nil {
		t.Fatal(err)
	}

	commands := runner.joined()

	for _, want := range []string{
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -d 203.0.113.0/24 -p tcp --dport 443 -j ACCEPT",
		"-w -A WT-EGRESS6 -m owner --uid-owner 20001 -d 2001:db8::/32 -p tcp --dport 8443 -j ACCEPT",
		"-w -A WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT",
	} {
		if !containsCommand(commands, want) {
			t.Errorf("missing %q in %v", want, commands)
		}
	}

	if containsCommand(commands, "-w -A WT-EGRESS -m owner --uid-owner 20001 -d 2001:db8::/32 -p tcp --dport 8443 -j ACCEPT") {
		t.Errorf("IPv6 rule was installed in the IPv4 chain: %v", commands)
	}

	if slices.Index(commands, "-w -A WT-EGRESS6 -m owner --uid-owner 20001 -d 2001:db8::/32 -p tcp --dport 8443 -j ACCEPT") > slices.Index(commands, "-w -A WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT") {
		t.Errorf("IPv6 egress allow does not precede the reject: %v", commands)
	}

	runner.commands = nil

	if err := manager.remove("demo", "demo-1"); err != nil {
		t.Fatal(err)
	}

	if !containsCommand(runner.joined(), "-w -D WT-EGRESS6 -m owner --uid-owner 20001 -d 2001:db8::/32 -p tcp --dport 8443 -j ACCEPT") {
		t.Errorf("IPv6 egress rule was not removed: %v", runner.joined())
	}
}

func TestEgressAllowsInternalFetchAndConfiguredCIDR(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	manager.setInternal("127.0.0.1", 9_500)

	if err := manager.add("demo", "demo-1", 20_001, 8_081, egressRule{
		CIDR: "203.0.113.0/24",
		Port: 443,
	}); err != nil {
		t.Fatal(err)
	}

	commands := runner.joined()

	for _, want := range []string{
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --dport 9500 -j ACCEPT",
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -d 203.0.113.0/24 -p tcp --dport 443 -j ACCEPT",
	} {
		if !containsCommand(commands, want) {
			t.Errorf("missing %q in %v", want, commands)
		}
	}

	if commands[len(commands)-1] != "-w -A WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT" {
		t.Errorf("configured egress rules do not precede the reject: %v", commands)
	}
}

func TestEgressFailsClosedWhenIPv6ChainCannotBeCreated(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)
	manager.run6 = func(args ...string) error {
		if len(args) > 1 && args[0] == "-w" && (args[1] == "-N" || args[1] == "-F") {
			return errors.New("ip6tables: not found")
		}

		return nil
	}

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err == nil {
		t.Fatal("expected an error when the IPv6 chain cannot be created")
	}

	if manager.chain6 {
		t.Error("IPv6 chain should not be marked ready")
	}
}

func TestEgressFailsClosedWhenIPv6RulesFail(t *testing.T) {
	runner := &fakeRunner{
		fail: func(args []string) error {
			if len(args) > 1 && args[0] == "-w" && args[1] == "-A" && strings.Contains(args[2], "WT-EGRESS6") {
				return errors.New("ip6tables: unavailable")
			}

			return nil
		},
	}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err == nil {
		t.Fatal("expected an error when the IPv6 rule cannot be installed")
	}

	if commands := runner.joined(); !containsCommand(commands, "-w -D WT-EGRESS -m owner --uid-owner 20001 -j REJECT") {
		t.Errorf("IPv4 rules were not rolled back after the IPv6 failure: %v", commands)
	}

	if _, ok := manager.rules["demo"]; ok {
		t.Error("failed IPv6 install left tracked rules")
	}
}

func TestEgressFailsClosedWithoutIptables(t *testing.T) {
	runner := &fakeRunner{
		fail: func(_ []string) error {
			return errors.New("iptables: not found")
		},
	}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err == nil {
		t.Fatal("expected an error when iptables is unavailable")
	}

	if manager.chainReady {
		t.Error("chain should not be marked ready after a failure")
	}
}

func TestEgressIPv6OptOut(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)
	manager.ipv6 = false

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err != nil {
		t.Fatal(err)
	}

	for _, command := range runner.joined() {
		if strings.Contains(command, "WT-EGRESS6") {
			t.Errorf("IPv6 rule installed despite opt-out: %q", command)
		}
	}
}

func TestEgressRejectsIPv6RulesWhenIPv6IsDisabled(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)
	manager.ipv6 = false

	if err := manager.add("demo", "demo-1", 20_001, 8_081, egressRule{
		CIDR: "2001:db8::/32",
		Port: 443,
	}); err == nil {
		t.Fatal("expected an error when an IPv6 rule is configured with IPv6 egress disabled")
	}

	if len(runner.commands) != 0 {
		t.Errorf("rules were installed despite the reject: %v", runner.joined())
	}
}

func TestEgressRejectsMissingIdentity(t *testing.T) {
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, (&fakeRunner{}).run)

	if err := manager.add("demo", "demo-1", 0, 8_081); err == nil {
		t.Error("uid 0 should be rejected")
	}

	if err := manager.add("demo", "demo-1", 20_001, 0); err == nil {
		t.Error("port 0 should be rejected")
	}
}

func TestEgressReplacesRulesForANewPort(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err != nil {
		t.Fatal(err)
	}

	if err := manager.add("demo", "demo-2", 20_001, 8_082); err != nil {
		t.Fatal(err)
	}

	if commands := runner.joined(); containsCommand(commands, "-w -D WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --sport 8081 -j ACCEPT") {
		t.Errorf("the draining launch lost its reply rule: %v", commands)
	}

	if err := manager.remove("demo", "demo-1"); err != nil {
		t.Fatal(err)
	}

	commands := runner.joined()
	if !containsCommand(commands, "-w -D WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --sport 8081 -j ACCEPT") {
		t.Errorf("old port rule was not removed: %v", commands)
	}

	if !containsCommand(commands, "-w -I WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --sport 8082 -j ACCEPT") {
		t.Errorf("new port rule was not added ahead of the reject: %v", commands)
	}

	for _, unwanted := range []string{
		"-w -D WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --dport 9999 -j ACCEPT",
		"-w -D WT-EGRESS -m owner --uid-owner 20001 -j REJECT",
		"-w -D WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT",
	} {
		if containsCommand(commands, unwanted) {
			t.Errorf("a rule the new launch needs was removed: %q", unwanted)
		}
	}
}

func TestEgressRuleLifecycle(t *testing.T) {
	runner := &fakeRunner{}
	manager := newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, runner.run)

	if err := manager.add("demo", "demo-1", 20_001, 8_081); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"-w -N WT-EGRESS",
		"-w -C OUTPUT -j WT-EGRESS",
		"-w -N WT-EGRESS6",
		"-w -C OUTPUT -j WT-EGRESS6",
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --dport 9999 -j ACCEPT",
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --sport 8081 -j ACCEPT",
		"-w -A WT-EGRESS -m owner --uid-owner 20001 -j REJECT",
		"-w -A WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT",
	}
	if got := runner.joined(); !reflect.DeepEqual(got, want) {
		t.Errorf("add commands =\n%v\nwant\n%v", got, want)
	}

	runner.commands = nil

	if err := manager.remove("demo", "demo-1"); err != nil {
		t.Fatal(err)
	}

	want = []string{
		"-w -D WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --dport 9999 -j ACCEPT",
		"-w -D WT-EGRESS -m owner --uid-owner 20001 -d 127.0.0.1 -p tcp --sport 8081 -j ACCEPT",
		"-w -D WT-EGRESS -m owner --uid-owner 20001 -j REJECT",
		"-w -D WT-EGRESS6 -m owner --uid-owner 20001 -j REJECT",
	}

	if got := runner.joined(); !reflect.DeepEqual(got, want) {
		t.Errorf("remove commands =\n%v\nwant\n%v", got, want)
	}

	runner.commands = nil

	if err := manager.shutdown(); err != nil {
		t.Fatal(err)
	}

	want = []string{
		"-w -D OUTPUT -j WT-EGRESS",
		"-w -F WT-EGRESS",
		"-w -X WT-EGRESS",
		"-w -D OUTPUT -j WT-EGRESS6",
		"-w -F WT-EGRESS6",
		"-w -X WT-EGRESS6",
	}

	if got := runner.joined(); !reflect.DeepEqual(got, want) {
		t.Errorf("shutdown commands =\n%v\nwant\n%v", got, want)
	}
}
