package desktop

import "github.com/orchael/desktopctl/internal/store"

// ShouldHibernate reports whether desktopctl configured this desktop for EC2
// hibernation at launch. Spot and nested-virtualization desktops use a normal
// power stop, which preserves EBS but discards RAM and running processes.
func ShouldHibernate(d *store.Desktop) bool {
	return d.MarketType != store.MarketSpot && !d.NestedVirt
}
