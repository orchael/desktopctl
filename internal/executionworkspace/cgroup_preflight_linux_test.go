package executionworkspace

import "testing"

func TestBrokerCgroupRequiresExactUnifiedSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name, membership string
		accept           bool
	}{
		{name: "delegated supervisor", membership: "0::" + brokerSupervisor + "\n", accept: true},
		{name: "outside broker", membership: "0::/system.slice/bridgectl.service\n"},
		{name: "no subgroup", membership: "0::" + brokerCgroup + "\n"},
		{name: "hybrid hierarchy", membership: "2:cpu:/\n0::" + brokerSupervisor + "\n"},
		{name: "untrusted child", membership: "0::" + brokerSupervisor + "/work\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if brokerCgroupMember(tc.membership) != tc.accept {
				t.Fatal("unexpected broker cgroup membership decision")
			}
		})
	}
}
