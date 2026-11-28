package search

import (
	"fmt"

	"github.com/ozgurcd/gograph/internal/graph"
)

// PreviouslyPassedTest is a selected test that already passed on identical
// inputs, so the run commands leave it out.
type PreviouslyPassedTest struct {
	Package string `json:"package"`
	Name    string `json:"name"`
	File    string `json:"file"`
}

// SkipPassed removes from the selection every runnable test for which passed
// reports a pass on identical inputs, rebuilding each package's -run patterns
// and commands, and lists the removed tests in PreviouslyPassed. Benchmarks
// are never skipped. A package whose tests all passed is dropped.
func (s *TestSelection) SkipPassed(passed func(importPath, dir, name string) bool) {
	kept := s.Packages[:0]
	for _, pkg := range s.Packages {
		var tests []SelectedTest
		var runNames, benchNames []string
		for _, test := range pkg.Tests {
			switch {
			case isGoTestEntryName(test.Name, "Benchmark"):
				benchNames = append(benchNames, test.Name)
			case passed(pkg.ImportPath, pkg.Dir, test.Name):
				s.PreviouslyPassed = append(s.PreviouslyPassed, PreviouslyPassedTest{Package: pkg.ImportPath, Name: test.Name, File: test.File})
				s.TestCount--
				if test.Resolution == "exact" {
					s.ExactCount--
				} else {
					s.PossibleCount--
				}
				continue
			default:
				runNames = append(runNames, test.Name)
			}
			tests = append(tests, test)
		}
		if len(tests) == len(pkg.Tests) {
			kept = append(kept, pkg)
			continue
		}
		if len(tests) == 0 {
			continue
		}
		pkg.Tests = tests
		pkg.RunAll = false
		pkg.RunPatterns = []string{}
		if len(runNames) > 0 {
			pkg.RunPatterns = anchoredTestPatterns(runNames, maxRunPatternBytes)
		}
		pkg.BenchPattern = anchoredTestPattern(benchNames)
		pkg.Commands = goTestCommands(pkg.ImportPath, s.BuildTags, false, pkg.RunPatterns, pkg.BenchPattern)
		kept = append(kept, pkg)
	}
	s.Packages = kept
}

// KeepPackages narrows the selection to the test packages keep accepts and
// adjusts the counts; Roots and Unselected still describe the whole change.
func (s *TestSelection) KeepPackages(keep func(pkg TestPackageSelection) bool) {
	kept := s.Packages[:0]
	for _, pkg := range s.Packages {
		if keep(pkg) {
			kept = append(kept, pkg)
			continue
		}
		for _, test := range pkg.Tests {
			if isGoTestEntryName(test.Name, "Benchmark") {
				continue
			}
			s.TestCount--
			if test.Resolution == "exact" {
				s.ExactCount--
			} else {
				s.PossibleCount--
			}
		}
	}
	s.Packages = kept
}

// NarrowToPackage keeps the selected tests of the package named packageName
// (a Go package name, its external test package name, or an import path) and
// marks the selector; it fails when no package in g has that name or path.
func (s *TestSelection) NarrowToPackage(g *graph.Graph, packageName string) error {
	names := map[string]string{} // package dir -> Go package name
	known := false
	for _, pkg := range g.Packages {
		names[pkg.Dir] = pkg.Name
		if pkg.Name == packageName || pkg.ImportPathBestEffort == packageName {
			known = true
		}
	}
	if !known {
		return fmt.Errorf("package %q matches no package in the graph (use a Go package name or import path)", packageName)
	}
	s.KeepPackages(func(pkg TestPackageSelection) bool {
		return pkg.ImportPath == packageName || names[pkg.Dir] == packageName || names[pkg.Dir]+"_test" == packageName
	})
	s.Selector += " --package " + packageName
	return nil
}
