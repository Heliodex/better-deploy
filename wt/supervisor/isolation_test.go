package main

import (
	"os"
	"testing"
)

// TestClosingOldLaunchKeepsNewIsolation models a blue/green deploy, where the old version stops after the new one is live.
func TestClosingOldLaunchKeepsNewIsolation(t *testing.T) {
	s := testSupervisor()
	s.cfg.stateDir = t.TempDir()
	s.cgroups = newCgroupManager(fakeCgroupRoot(t))
	s.egress = newEgressManager("iptables", "ip6tables", "127.0.0.1", 9_999, (&fakeRunner{}).run)
	plans := make([]*isolationPlan, 2)

	for i := range plans {
		plan, err := s.prepareIsolation(&app{
			name: "demo",
		}, appConfig{})
		if err != nil {
			t.Fatal(err)
		}

		if plan.cgroup, err = s.cgroups.create(plan.id, appConfig{}); err != nil {
			t.Fatal(err)
		}

		plan.app.uid = 20_001
		plan.app.port = 8_081 + i

		if err := s.applyEgress(plan.app, plan.id); err != nil {
			t.Fatal(err)
		}

		plans[i] = plan
	}

	plans[0].close(s)

	if _, err := os.Stat(plans[0].cgroup); !os.IsNotExist(err) {
		t.Errorf("old cgroup still exists: %v", err)
	}

	if _, err := os.Stat(plans[1].cgroup); err != nil {
		t.Errorf("new cgroup is gone: %v", err)
	}

	rules := s.egress.rules["demo"]
	if rules == nil || !rules.v4.reject || !rules.v6.reject || len(rules.v4.accepts) != 2 {
		t.Fatalf("new launch's rules = %+v", rules)
	}

	plans[1].close(s)

	if s.egress.rules["demo"] != nil {
		t.Error("rules remain after the last launch closed")
	}
}
