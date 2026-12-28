package verification

import "testing"

func TestRoles(t *testing.T) {
	for _, x := range []struct{ role, s, want string }{
		{"partners_with", "QBIM samarbetar med United Spaces", "verified"},
		{"partners_with", "QBIM samarbetar inte med United Spaces", "denied"},
		{"partners_with", "QBIM may partner with United Spaces", "rejected"},
		{"partners_with", "QBIM discusses United Spaces as partner", "ambiguous"},
		{"issuing_agent_for", "United Spaces is issuing agent for QBIM", "verified"},
		{"certified_adviser_for", "United Spaces är Certified Adviser för QBIM", "verified"},
		{"employed_by", "United Spaces is CEO of QBIM", "verified"},
		{"invests_in", "United Spaces invests in QBIM", "rejected"},
	} {
		if got := Role(x.role, "QBIM", "United Spaces", x.s, x.s); got != x.want {
			t.Error(x, got)
		}
	}
}

// Stored decisions are evaluated again only under a new version.
func TestVersion(t *testing.T) {
	if Version != "issuer-v3" {
		t.Errorf("version = %s, want issuer-v3", Version)
	}
}
