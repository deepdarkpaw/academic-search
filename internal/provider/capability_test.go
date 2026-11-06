package provider

import (
	"testing"

	"academic-search/internal/domain"
)

func TestClampPageSize(t *testing.T) {
	sd := KnownCapability(domain.ProviderScienceDirect)
	if got := sd.ClampPageSize(80); got != 50 {
		t.Fatalf("sciencedirect clamp 80 = %d", got)
	}
	wos := KnownCapability(domain.ProviderWOS)
	if got := wos.ClampPageSize(80); got != 50 {
		t.Fatalf("wos clamp 80 = %d", got)
	}
	basic := WithSpringerPlan(KnownCapability(domain.ProviderSpringer), "basic")
	if got := basic.ClampPageSize(100); got != 25 {
		t.Fatalf("springer basic = %d", got)
	}
}
