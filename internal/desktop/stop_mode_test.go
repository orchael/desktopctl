package desktop

import (
	"testing"

	"github.com/orchael/desktopctl/internal/store"
)

func TestShouldHibernate(t *testing.T) {
	tests := []struct {
		name       string
		desktop    store.Desktop
		configured bool
		want       bool
	}{
		{name: "on demand", desktop: store.Desktop{MarketType: store.MarketOnDemand}, configured: true, want: true},
		{name: "legacy on demand", desktop: store.Desktop{}, configured: true, want: true},
		{name: "new spot", desktop: store.Desktop{MarketType: store.MarketSpot}, configured: true, want: true},
		{name: "old spot", desktop: store.Desktop{MarketType: store.MarketSpot}},
		{name: "unsupported on demand", desktop: store.Desktop{MarketType: store.MarketOnDemand}},
		{name: "nested virtualization", desktop: store.Desktop{MarketType: store.MarketOnDemand, NestedVirt: true}, configured: true},
		{name: "spot nested virtualization", desktop: store.Desktop{MarketType: store.MarketSpot, NestedVirt: true}, configured: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ShouldHibernate(&tt.desktop, tt.configured); got != tt.want {
				t.Fatalf("ShouldHibernate() = %t, want %t", got, tt.want)
			}
		})
	}
}
