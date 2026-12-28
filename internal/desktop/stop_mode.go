package desktop

import "github.com/orchael/desktopctl/internal/store"

// ShouldHibernate uses EC2's live launch configuration. Older Spot desktops
// and unsupported instance types lack hibernation even when newer ones have it.
func ShouldHibernate(d *store.Desktop, hibernationConfigured bool) bool {
	return !d.NestedVirt && hibernationConfigured
}
