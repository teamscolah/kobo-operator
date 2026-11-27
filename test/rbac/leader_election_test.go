package rbac

import (
	"os"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// Without this rule the manager cannot take its lease and starts no controllers, which looks
// like the operator ignoring every KoboToolbox rather than a permissions failure.
func TestLeaderElectionRoleGrantsLeases(t *testing.T) {
	raw, err := os.ReadFile("../../config/rbac/leader_election_role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	role := rbacv1.Role{}
	if err := yaml.UnmarshalStrict(raw, &role); err != nil {
		t.Fatal(err)
	}
	for _, rule := range role.Rules {
		if slices.Contains(rule.APIGroups, "coordination.k8s.io") && slices.Contains(rule.Resources, "leases") {
			for _, verb := range []string{"get", "create", "update"} {
				if !slices.Contains(rule.Verbs, verb) {
					t.Errorf("leases rule lacks %q", verb)
				}
			}
			return
		}
	}
	t.Fatal("leader-election role has no coordination.k8s.io leases rule")
}
