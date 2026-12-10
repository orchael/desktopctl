package desktop

import (
	"testing"

	"github.com/orchael/desktopctl/internal/store"
)

func TestShouldHibernate(t *testing.T) {
	tests := []struct {
		name    string
		desktop store.Desktop
		want    bool
	}{
		{name: "on demand", desktop: store.Desktop{MarketType: store.MarketOnDemand}, want: true},
		{name: "legacy on demand", desktop: store.Desktop{}, want: true},
		{name: "spot", desktop: store.Desktop{MarketType: store.MarketSpot}},
		{name: "nested virtualization", desktop: store.Desktop{MarketType: store.MarketOnDemand, NestedVirt: true}},
		{name: "spot nested virtualization", desktop: store.Desktop{MarketType: store.MarketSpot, NestedVirt: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ShouldHibernate(&tt.desktop); got != tt.want {
				t.Fatalf("ShouldHibernate() = %t, want %t", got, tt.want)
			}
		})
	}
}
