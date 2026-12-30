// Per-app egress rules for untrusted tenants. The app keeps inherit-network so it can reach the
// loopback storage service, and iptables/ip6tables owner matches limit that uid.

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type (
	// egressLaunchRules is the accept rules one launch needs, as exact rule suffixes.
	egressLaunchRules struct {
		v4, v6 [][]string
	}

	// egressInstalled tracks what one chain holds for an app, so rules can be deleted again.
	egressInstalled struct {
		accepts [][]string
		reject bool
	}

	// egressAppRules keeps the rules of an app's live launches, which share one uid.
	egressAppRules struct {
		uid int
		launches map[string]egressLaunchRules
		v4, v6 egressInstalled
	}

	// egressLaunch is one process a handover adopted. A launch with rejectAll may reach nothing.
	egressLaunch struct {
		app, id string
		uid, port int
		extra []egressRule
		rejectAll bool
	}

	egressRun func(args ...string) error

	// egressManager owns the IPv4 and IPv6 chains and the rules for each app. The runners are injectable so tests never touch a live firewall.
	egressManager struct {
		mu sync.Mutex
		storageIP string
		storagePort int
		internalIP string
		internalPort int
		run4, run6 egressRun
		ipv6, chainReady, chain6 bool
		rules map[string]*egressAppRules
	}
)

const (
	egressChain = "WT-EGRESS"
	egressChain6 = "WT-EGRESS6"
	// egressRetired is appended to the previous supervisor's chains while a handover replaces them.
	egressRetired = "-OLD"
)

// commandRunner executes one iptables invocation and includes its output in the error.
func commandRunner(bin string) egressRun {
	return func(args ...string) error {
		cmd := exec.CommandContext(context.Background(), bin, args...)

		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", bin, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}

		return nil
	}
}

func containsRule(rules [][]string, rule []string) bool {
	return slices.ContainsFunc(rules, func(other []string) bool {
		return slices.Equal(other, rule)
	})
}

// dropRetired removes chains left by a handover, which only exist while one is replacing them or after it failed.
func (m *egressManager) dropRetired() {
	for _, chain := range []struct {
		name string
		run egressRun
	}{
		{
			name: egressChain + egressRetired,
			run: m.run4,
		},
		{
			name: egressChain6 + egressRetired,
			run: m.run6,
		},
	} {
		_ = chain.run("-w", "-D", "OUTPUT", "-j", chain.name)
		_ = chain.run("-w", "-F", chain.name)
		_ = chain.run("-w", "-X", chain.name)
	}
}

// setInternal allows each app to reach the supervisor's internal fetch listener. It is called before any app launches.
func (m *egressManager) setInternal(ip string, port int) {
	m.mu.Lock()

	defer m.mu.Unlock()

	m.internalIP, m.internalPort = ip, port
}

// shutdown removes both OUTPUT jumps, flushes the chains and deletes them.
func (m *egressManager) shutdown() error {
	m.mu.Lock()

	defer m.mu.Unlock()

	m.rules = map[string]*egressAppRules{}

	var firstErr error

	for _, chain := range []struct {
		name string
		run egressRun
		ready *bool
	}{
		{
			name: egressChain,
			run: m.run4,
			ready: &m.chainReady,
		},
		{
			name: egressChain6,
			run: m.run6,
			ready: &m.chain6,
		},
	} {
		if !*chain.ready {
			continue
		}

		for _, args := range [][]string{
			{"-w", "-D", "OUTPUT", "-j", chain.name},
			{"-w", "-F", chain.name},
			{"-w", "-X", chain.name},
		} {
			if err := chain.run(args...); err != nil && firstErr == nil {
				firstErr = err
			}
		}

		*chain.ready = false
	}

	return firstErr
}

// ensureChain creates one chain if needed and hooks it into OUTPUT once. The caller holds the manager lock.
func ensureChain(run egressRun, chain string, ready *bool) error {
	if *ready {
		return nil
	}

	if err := run("-w", "-N", chain); err != nil {
		// The chain normally exists already; flush it so old per-app rules do not survive a restart.
		if flushErr := run("-w", "-F", chain); flushErr != nil {
			return fmt.Errorf("create egress chain %s: %w", chain, err)
		}
	}

	if err := run("-w", "-C", "OUTPUT", "-j", chain); err != nil {
		if err := run("-w", "-A", "OUTPUT", "-j", chain); err != nil {
			return fmt.Errorf("hook egress chain %s into OUTPUT: %w", chain, err)
		}
	}

	*ready = true

	return nil
}

func newEgressManager(bin, bin6, storageIP string, storagePort int, runner func(args ...string) error) *egressManager {
	manager := &egressManager{
		storageIP: storageIP,
		storagePort: storagePort,
		ipv6: true,
		rules: map[string]*egressAppRules{},
	}

	if runner != nil {
		manager.run4 = runner
		manager.run6 = runner
	} else {
		manager.run4 = commandRunner(bin)
		manager.run6 = commandRunner(bin6)
	}

	return manager
}

// ownerRule builds one rule scoped to an app uid.
func ownerRule(uid int, args ...string) []string {
	return append([]string{"-m", "owner", "--uid-owner", strconv.Itoa(uid)}, args...)
}

// acceptTCP allows one destination and port for an app uid.
func acceptTCP(uid int, destination string, port int) []string {
	return ownerRule(uid, "-d", destination, "-p", "tcp", "--dport", strconv.Itoa(port), "-j", "ACCEPT")
}

// sync moves the installed rules to the wanted accepts, with a final reject while any launch remains.
// New accepts go ahead of an existing reject, which stays in place, so the uid is never unrestricted during a change.
func (i *egressInstalled) sync(run egressRun, chain string, uid int, want [][]string, reject bool) error {
	for _, rule := range want {
		if containsRule(i.accepts, rule) {
			continue
		}

		op := "-A"

		if i.reject {
			op = "-I"
		}

		if err := run(append([]string{"-w", op, chain}, rule...)...); err != nil {
			return err
		}

		i.accepts = append(i.accepts, rule)
	}

	last := ownerRule(uid, "-j", "REJECT")

	if reject && !i.reject {
		if err := run(append([]string{"-w", "-A", chain}, last...)...); err != nil {
			return err
		}

		i.reject = true
	}

	var (
		firstErr error
		kept [][]string
	)

	for _, rule := range i.accepts {
		if containsRule(want, rule) {
			kept = append(kept, rule)
			continue
		}

		if err := run(append([]string{"-w", "-D", chain}, rule...)...); err != nil {
			kept = append(kept, rule)

			if firstErr == nil {
				firstErr = err
			}
		}
	}

	i.accepts = kept

	if reject || !i.reject {
		return firstErr
	}

	if err := run(append([]string{"-w", "-D", chain}, last...)...); err != nil {
		if firstErr == nil {
			firstErr = err
		}

		return firstErr
	}

	i.reject = false

	return firstErr
}

// launchRules is the accept rule set for one launch. The reply rule is owner-scoped too. Storage and the internal fetch listener are IPv4 loopback only, so IPv6 allows only configured destinations.
func (m *egressManager) launchRules(uid, appPort int, v4, v6 []egressRule) egressLaunchRules {
	rules := egressLaunchRules{
		v4: [][]string{acceptTCP(uid, m.storageIP, m.storagePort)},
	}

	if m.internalIP != "" && m.internalPort > 0 {
		rules.v4 = append(rules.v4, acceptTCP(uid, m.internalIP, m.internalPort))
	}

	for _, rule := range v4 {
		rules.v4 = append(rules.v4, acceptTCP(uid, rule.CIDR, rule.Port))
	}

	for _, rule := range v6 {
		rules.v6 = append(rules.v6, acceptTCP(uid, rule.CIDR, rule.Port))
	}

	rules.v4 = append(rules.v4, ownerRule(uid, "-d", "127.0.0.1", "-p", "tcp", "--sport", strconv.Itoa(appPort), "-j", "ACCEPT"))

	return rules
}

// syncApp installs the union of the rules every live launch of the app needs. The caller holds the manager lock.
func (m *egressManager) syncApp(app string, rules *egressAppRules) error {
	var v4, v6 [][]string

	for _, launch := range slices.Sorted(maps.Keys(rules.launches)) {
		for _, rule := range rules.launches[launch].v4 {
			if !containsRule(v4, rule) {
				v4 = append(v4, rule)
			}
		}

		for _, rule := range rules.launches[launch].v6 {
			if !containsRule(v6, rule) {
				v6 = append(v6, rule)
			}
		}
	}

	reject := len(rules.launches) > 0

	if err := rules.v4.sync(m.run4, egressChain, rules.uid, v4, reject); err != nil {
		return fmt.Errorf("IPv4 egress rules for %s: %w", app, err)
	}

	if !m.ipv6 {
		return nil
	}

	if err := rules.v6.sync(m.run6, egressChain6, rules.uid, v6, reject); err != nil {
		return fmt.Errorf("IPv6 egress rules for %s: %w", app, err)
	}

	return nil
}

// removeLaunch drops one launch's rules and forgets the app once nothing is installed. The caller holds the manager lock.
func (m *egressManager) removeLaunch(app, launch string) error {
	rules := m.rules[app]
	if rules == nil {
		return nil
	}

	delete(rules.launches, launch)

	err := m.syncApp(app, rules)
	if len(rules.launches) == 0 && err == nil {
		delete(m.rules, app)
	}

	return err
}

// install records one launch's rules and applies them, restoring the previous state on failure. The caller holds the manager lock.
func (m *egressManager) install(app, launch string, uid int, wanted egressLaunchRules) error {
	rules := m.rules[app]
	if rules == nil {
		rules = &egressAppRules{
			uid: uid,
			launches: map[string]egressLaunchRules{},
		}
		m.rules[app] = rules
	}

	if rules.uid != uid {
		return fmt.Errorf("egress rules for %s belong to uid %d, not %d", app, rules.uid, uid)
	}

	rules.launches[launch] = wanted

	if err := m.syncApp(app, rules); err != nil {
		_ = m.removeLaunch(app, launch)

		return fmt.Errorf("install %w", err)
	}

	return nil
}

// remove deletes the rules only this launch needs, leaving those of the app's other launches and both chains.
func (m *egressManager) remove(app, launch string) error {
	m.mu.Lock()

	defer m.mu.Unlock()

	return m.removeLaunch(app, launch)
}

// splitEgress separates configured rules by address family so each reaches the matching iptables chain.
func splitEgress(rules []egressRule) (v4, v6 []egressRule) {
	for _, rule := range rules {
		if prefix, err := netip.ParsePrefix(rule.CIDR); err == nil && !prefix.Addr().Is4() {
			v6 = append(v6, rule)
			continue
		}

		v4 = append(v4, rule)
	}

	return v4, v6
}

// add installs the rules for one launch. A blue/green deploy runs two launches under the same uid, so both keep their rules until each one is removed.
func (m *egressManager) add(app, launch string, uid, appPort int, extra ...egressRule) error {
	if uid <= 0 {
		return errors.New("egress rules need a non-zero app uid")
	}

	if appPort <= 0 {
		return errors.New("egress rules need the app's listening port")
	}

	if m.storageIP == "" || m.storagePort <= 0 {
		return errors.New("egress rules need the storage address")
	}

	m.mu.Lock()

	defer m.mu.Unlock()

	extra4, extra6 := splitEgress(extra)
	if len(extra6) > 0 && !m.ipv6 {
		return fmt.Errorf("add IPv6 egress rules for %s: IPv6 egress is disabled with WT_IPV6_EGRESS=off", app)
	}

	if err := ensureChain(m.run4, egressChain, &m.chainReady); err != nil {
		return err
	}

	if m.ipv6 {
		if err := ensureChain(m.run6, egressChain6, &m.chain6); err != nil {
			return err
		}
	}

	return m.install(app, launch, uid, m.launchRules(uid, appPort, extra4, extra6))
}

// adopt replaces the previous supervisor's chains with rules for the launches that survived a handover.
// The old chains keep filtering under a retired name until the new ones are complete and hooked, so no launch is ever unrestricted. After an error the old chains stay in place and the caller must stop the apps.
func (m *egressManager) adopt(launches []egressLaunch) error {
	type family struct {
		name string
		run egressRun
		ready *bool
	}

	m.mu.Lock()

	defer m.mu.Unlock()

	families := []family{
		{
			name: egressChain,
			run: m.run4,
			ready: &m.chainReady,
		},
	}

	if m.ipv6 {
		families = append(families, family{
			name: egressChain6,
			run: m.run6,
			ready: &m.chain6,
		})
	}

	for _, chain := range families {
		// The previous supervisor has no chain if it never installed a rule. If the rename failed for another reason, creating the chain fails too.
		_ = chain.run("-w", "-E", chain.name, chain.name+egressRetired)

		if err := chain.run("-w", "-N", chain.name); err != nil {
			return fmt.Errorf("create egress chain %s: %w", chain.name, err)
		}
	}

	for _, launch := range launches {
		var rules egressLaunchRules

		if !launch.rejectAll {
			v4, v6 := splitEgress(launch.extra)
			rules = m.launchRules(launch.uid, launch.port, v4, v6)
		}

		if err := m.install(launch.app, launch.id, launch.uid, rules); err != nil {
			return err
		}
	}

	for _, chain := range families {
		if err := chain.run("-w", "-I", "OUTPUT", "-j", chain.name); err != nil {
			return fmt.Errorf("hook egress chain %s into OUTPUT: %w", chain.name, err)
		}

		*chain.ready = true
	}

	m.dropRetired()

	return nil
}
