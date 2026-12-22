package repository

import "testing"

func TestBuildBenchmarkPackageSeedCreatesIndependentPackageAndItems(t *testing.T) {
	first, firstItems := buildBenchmarkPackageSeed("PKG-001", "sig_test", 1)
	second, secondItems := buildBenchmarkPackageSeed("PKG-001", "sig_test", 2)

	if first.ID != "PKG-001-E000001" || second.ID != "PKG-001-E000002" {
		t.Fatalf("unexpected benchmark package IDs %q and %q", first.ID, second.ID)
	}
	if first.Signature != "sig_test" || second.Signature != "sig_test" {
		t.Fatalf("benchmark package signature was not preserved")
	}
	if len(firstItems) != 2 || len(secondItems) != 2 {
		t.Fatalf("item counts = %d and %d, want two per package", len(firstItems), len(secondItems))
	}
	if firstItems[0].PackageID != first.ID || secondItems[0].PackageID != second.ID {
		t.Fatalf("items were not linked to their package IDs")
	}
	if firstItems[0].ID == secondItems[0].ID {
		t.Fatalf("benchmark item IDs must be unique across workflows")
	}
}
