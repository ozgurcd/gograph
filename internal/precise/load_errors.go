package precise

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// importedAsPattern matches the type checker's report for an import whose
// package clause names a different package than the importing file uses:
// "example.com/dep/unix" imported as agy and not used.
var importedAsPattern = regexp.MustCompile(`^"([^"]+)" imported as (\S+) and not used`)

// packageLoadErrorIn reports Package.Errors with the position of each error
// (relative to root when it lies inside it). When an error comes from a
// dependency whose source declares an unexpected package name, it also names
// the directory that source was loaded from and whether that directory is the
// repository, its vendor tree, the module cache or a gograph revision tree,
// followed by the Go environment that chose it. env is the loader
// environment; nil uses the process environment.
func packageLoadErrorIn(initial []*packages.Package, root string, env []string) error {
	seen := make(map[string]struct{})
	var problems []string
	type importedAs struct {
		dep      *packages.Package
		declared string
	}
	origins := make(map[string]importedAs)
	packages.Visit(initial, nil, func(pkg *packages.Package) {
		name := pkg.PkgPath
		if name == "" {
			name = pkg.ID
		}
		for _, pkgErr := range pkg.Errors {
			message := strings.Join(strings.Fields(pkgErr.Msg), " ")
			if message == "" {
				message = "unknown package error"
			}
			problem := name + ": " + message
			if position := displayErrorPosition(pkgErr.Pos, root); position != "" {
				problem = position + ": " + problem
			}
			if _, ok := seen[problem]; ok {
				continue
			}
			seen[problem] = struct{}{}
			problems = append(problems, problem)
			if match := importedAsPattern.FindStringSubmatch(message); match != nil {
				if _, known := origins[match[1]]; !known {
					origins[match[1]] = importedAs{dep: pkg.Imports[match[1]], declared: match[2]}
				}
			}
		}
	})
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	const detailLimit = 3
	details := problems
	if len(details) > detailLimit {
		details = details[:detailLimit]
	}
	message := strings.Join(details, "; ")
	if remaining := len(problems) - len(details); remaining > 0 {
		message += fmt.Sprintf("; and %d more", remaining)
	}
	if len(origins) > 0 {
		settings, environment := loaderEnvironment(root, env)
		paths := make([]string, 0, len(origins))
		for path := range origins {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			message += "; cause: " + dependencyOrigin(origins[path].dep, path, origins[path].declared, root, settings["GOMODCACHE"])
		}
		if isRevisionTree(root) {
			message += "; the analyzed tree is a gograph --rev tree: " + root
		}
		message += "; " + environment
	}
	return fmt.Errorf("precise package loading reported %d error(s): %s", len(problems), message)
}

// displayErrorPosition returns "file:line:col" with the file relative to
// root when it is inside root; "" for errors without a position.
func displayErrorPosition(position, root string) string {
	if position == "" || position == "-" {
		return ""
	}
	if root == "" {
		return position
	}
	file, rest := position, ""
	// Positions are path:line[:col]; split before the line number.
	if index := strings.Index(position, ".go:"); index >= 0 {
		file, rest = position[:index+3], position[index+3:]
	}
	if rel, ok := relativeInside(root, file); ok {
		return rel + rest
	}
	return position
}

// dependencyOrigin describes where the loader found the source of an import
// whose files declare another package name.
func dependencyOrigin(dep *packages.Package, path, declared, root, moduleCache string) string {
	if dep == nil {
		return fmt.Sprintf("the files loaded for %q declare package %s; the loader did not report their directory", path, declared)
	}
	files := dep.GoFiles
	if len(files) == 0 {
		files = dep.CompiledGoFiles
	}
	if len(files) == 0 {
		return fmt.Sprintf("the files loaded for %q declare package %s; the loader reported no files for it", path, declared)
	}
	dir := filepath.Dir(files[0])
	description := fmt.Sprintf("the files loaded for %q declare package %s; they come from %s (%s)", path, declared, dir, sourceLocationKind(dir, root, moduleCache))
	if dep.Module != nil {
		module := dep.Module.Path
		if dep.Module.Version != "" {
			module += "@" + dep.Module.Version
		}
		if dep.Module.Replace != nil {
			module += " replaced by " + dep.Module.Replace.Path
			if dep.Module.Replace.Version != "" {
				module += "@" + dep.Module.Replace.Version
			}
		}
		description += ", module " + module
	}
	return description + "; a damaged or different module cache, a replace directive, a workspace (go.work) or a GOFLAGS -overlay can cause this"
}

// sourceLocationKind classifies a dependency directory.
func sourceLocationKind(dir, root, moduleCache string) string {
	if root != "" {
		if rel, ok := relativeInside(root, dir); ok {
			if rel == "vendor" || strings.HasPrefix(rel, "vendor/") {
				return "the repository's vendor directory"
			}
			return "inside the analyzed tree"
		}
	}
	if moduleCache != "" {
		if _, ok := relativeInside(moduleCache, dir); ok {
			return "the module cache GOMODCACHE"
		}
	}
	return "outside the analyzed tree and the module cache"
}

// isRevisionTree reports whether root is a tree extracted for --rev, under
// .gograph/revs or the shared gograph revs cache.
func isRevisionTree(root string) bool {
	slashed := filepath.ToSlash(root)
	return strings.Contains(slashed, "/.gograph/revs/") || strings.Contains(slashed, "/gograph/revs/")
}

func relativeInside(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// loaderEnvironment reports the Go settings that select dependency source,
// as the loader saw them, both as values and as one display line.
func loaderEnvironment(root string, env []string) (map[string]string, string) {
	names := []string{"GOMODCACHE", "GOFLAGS", "GOWORK", "GOOS", "GOARCH"}
	command := exec.Command("go", append([]string{"env"}, names...)...)
	command.Dir, command.Env = root, env
	output, err := command.Output()
	if err != nil {
		return nil, "go env could not be read: " + err.Error()
	}
	values := strings.Split(strings.TrimRight(string(output), "\n"), "\n")
	settings := make(map[string]string, len(names))
	parts := make([]string, 0, len(names))
	for index, name := range names {
		value := ""
		if index < len(values) {
			value = strings.TrimSpace(values[index])
		}
		settings[name] = value
		if value == "" {
			value = "(empty)"
		}
		parts = append(parts, name+"="+value)
	}
	return settings, "loader environment: " + strings.Join(parts, " ")
}
