package scanner

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"strings"
)

// IsIgnoreTool reports whether source carries //go:build ignore: a file no
// build includes (a generator or tool run with go run), not a platform
// variant of its package.
func IsIgnoreTool(source []byte) bool {
	for _, line := range strings.Split(string(source), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "//") {
			return false
		}
		if constraint.IsGoBuild(line) {
			expr, err := constraint.Parse(line)
			return err == nil && expr.String() == "ignore"
		}
	}
	return false
}

// PackageClause returns the package name source declares, or "" when its
// package clause cannot be read.
func PackageClause(source []byte) string {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.PackageClauseOnly)
	if err != nil || file.Name == nil {
		return ""
	}
	return file.Name.Name
}

// InactiveVariant reports whether an inactive file is a variant of the
// package its directory builds: not an ignore tool, and declaring one of
// activePackages (names without _test) when the directory has active files.
func InactiveVariant(source []byte, activePackages map[string]bool) bool {
	if IsIgnoreTool(source) {
		return false
	}
	if len(activePackages) == 0 {
		return true
	}
	name := PackageClause(source)
	return name == "" || activePackages[strings.TrimSuffix(name, "_test")]
}
