package search

import "testing"

// TestSelectionCountsFollowNarrowing checks that the exact and possible
// counts of a selection and of each package stay equal to the tests listed
// after passed tests or whole packages are left out.
func TestSelectionCountsFollowNarrowing(t *testing.T) {
	build := func() *TestSelection {
		return &TestSelection{
			TestCount: 4, ExactCount: 2, PossibleCount: 2,
			Packages: []TestPackageSelection{
				{ImportPath: "example.com/a", ExactCount: 1, PossibleCount: 1, Tests: []SelectedTest{{Name: "TestA", Resolution: "exact"}, {Name: "TestB", Resolution: "possible"}}},
				{ImportPath: "example.com/b", ExactCount: 1, PossibleCount: 1, Tests: []SelectedTest{{Name: "TestC", Resolution: "exact"}, {Name: "BenchmarkD", Resolution: "possible"}}},
			},
		}
	}
	check := func(name string, selection *TestSelection) {
		t.Helper()
		total, exact, possible := 0, 0, 0
		for _, pkg := range selection.Packages {
			exactHere, possibleHere := 0, 0
			for _, test := range pkg.Tests {
				if test.Resolution == "exact" {
					exactHere++
				} else {
					possibleHere++
				}
			}
			if pkg.ExactCount != exactHere || pkg.PossibleCount != possibleHere {
				t.Errorf("%s: %s counts %d exact, %d possible; it lists %d and %d", name, pkg.ImportPath, pkg.ExactCount, pkg.PossibleCount, exactHere, possibleHere)
			}
			total, exact, possible = total+len(pkg.Tests), exact+exactHere, possible+possibleHere
		}
		if selection.TestCount != total || selection.ExactCount != exact || selection.PossibleCount != possible {
			t.Errorf("%s: counts %d (%d exact, %d possible), listed %d (%d, %d)", name, selection.TestCount, selection.ExactCount, selection.PossibleCount, total, exact, possible)
		}
	}
	skipped := build()
	skipped.SkipPassed(func(_, _, name string) bool { return name == "TestB" })
	check("SkipPassed", skipped)
	kept := build()
	kept.KeepPackages(func(pkg TestPackageSelection) bool { return pkg.ImportPath == "example.com/a" })
	check("KeepPackages", kept)
}
