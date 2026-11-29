// Package testmemory remembers which Go tests passed on exactly the same
// inputs, across worktrees and clones, so a lane can skip a repeated run.
//
// A test's inputs are keyed conservatively: the bytes of every file in its
// package directory and in every in-module package that directory imports,
// transitively (non-Go files and testdata included), the module files, the Go
// version and build environment, the build tags, the go test flags the caller
// names, extra input paths the caller names, and the current values of every
// environment variable the closure reads by name. Any change to any of these
// changes the key, so a recorded pass is never reported for different inputs.
// Inputs outside that set (network services, files read outside the closure,
// environment read through computed names) are not observed; callers name
// such paths with extra inputs or do not record those tests. Package lists
// every call in the closure that reads such an input and, on a precise graph,
// which tests may reach one; only those tests are left unrecorded.
package testmemory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	goscanner "go/scanner"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/ozgurcd/gograph/internal/gitenv"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/graphstore"
)

const (
	// DirEnv overrides the memory directory; "off" disables test memory.
	DirEnv = "GOGRAPH_TEST_MEMORY_DIR"
	// maxStoreBytes caps the memory directory; least recently used records go.
	maxStoreBytes int64 = 256 << 20
	schemaVersion       = "gograph.test-memory.v1"
	recordSuffix        = ".json"
	lockWait            = 30 * time.Second
)

// buildEnvironment names the environment variables that change how go test
// builds or runs every package, so they are part of every key.
var buildEnvironment = []string{
	"CGO_ENABLED", "CGO_CFLAGS", "CGO_LDFLAGS", "CC", "CXX", "GOARCH", "GOARM", "GOAMD64",
	"GODEBUG", "GOEXPERIMENT", "GOFLAGS", "GOOS", "GOWORK", "GO111MODULE",
}

// Options select the parts of a key that the graph does not hold.
type Options struct {
	// GoFlags are the go test flags of the run (for example "-race -short");
	// a pass with other flags is a different input.
	GoFlags string
	// Inputs are extra repository-relative files or directories the tests read.
	Inputs []string
	// BuildTags, when set, are the tags of the run (gograph --tags); otherwise
	// the graph's recorded tags, which gograph's printed commands pass.
	BuildTags []string
	// TrustEnv accepts environment reads the key cannot name (os.Environ,
	// os.ExpandEnv, os.Getenv with a computed name). Without it such a
	// package has no memory.
	TrustEnv bool
}

// unnamedEnvAccessors read environment the key cannot name; os.Getenv and
// os.LookupEnv are unnamed only when the graph recorded no literal key there.
var unnamedEnvAccessors = map[string]bool{
	"os.Environ": true, "syscall.Environ": true, "os.ExpandEnv": true,
	// A started process inherits the whole environment and may read any file.
	"exec.Command": true, "exec.CommandContext": true, "os.StartProcess": true, "syscall.Exec": true,
}

var namedEnvAccessors = map[string]bool{
	"os.Getenv": true, "os.LookupEnv": true, "syscall.Getenv": true,
}

// externalServiceAccessors open connections to databases and network
// services, whose state can change a test's result with no code change. Plain
// HTTP clients and httptest servers are deliberately absent: they are mostly
// local and repeatable, and refusing them would rerun many tests for little
// safety. Calls are matched by the package name as written (an aliased import
// or a method on a dialer value is not matched).
var externalServiceAccessors = map[string]bool{
	"sql.Open": true, "sql.OpenDB": true, "sqlx.Open": true, "sqlx.Connect": true, "sqlx.MustConnect": true,
	"gorm.Open": true, "pgx.Connect": true, "pgx.ConnectConfig": true,
	"pgxpool.New": true, "pgxpool.NewWithConfig": true, "pgxpool.Connect": true,
	"net.Dial": true, "net.DialTimeout": true, "net.DialTCP": true, "net.DialUDP": true, "net.DialIP": true, "net.DialUnix": true,
	"grpc.Dial": true, "grpc.DialContext": true, "grpc.NewClient": true,
	"redis.NewClient": true, "redis.NewClusterClient": true, "redis.NewFailoverClient": true, "redis.NewUniversalClient": true,
	"mongo.Connect": true, "mongo.NewClient": true,
	"amqp.Dial": true, "amqp.DialConfig": true, "amqp.DialTLS": true,
	"nats.Connect": true, "kafka.Dial": true, "kafka.DialContext": true, "sarama.NewClient": true,
}

// Memory computes keys over one graph and reads and writes the shared store.
type Memory struct {
	root       string
	g          *graph.Graph
	options    Options
	dir        string
	byImport   map[string]string   // import path -> package dir
	imports    map[string][]string // package dir -> imported in-module dirs
	packages   map[string]bool     // package dirs
	digests    map[string]string   // dir -> content digest (memoized)
	filesByDir map[string][]string // package dir -> its Go files
	literals   map[string][]string // package dir -> literal repository paths (memoized)
	goVersion  string
	modulePath string
	base       string // digest of module files, environment, flags, inputs
	index      *reachIndex
	vars       map[string]map[string][]string // package dir -> package variable references (memoized)
	held       map[string][]heldLiteral       // package dir -> function literals package variables hold (memoized with vars)
}

// Open prepares test memory for g rooted at root, or ok=false when it is
// disabled. err reports a module layout whose inputs cannot be bounded
// (local replace directives, go.work); then no test is ever skipped.
func Open(root string, g *graph.Graph, options Options) (*Memory, bool, error) {
	dir := strings.TrimSpace(os.Getenv(DirEnv))
	if strings.EqualFold(dir, "off") {
		return nil, false, nil
	}
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, false, nil
		}
		dir = filepath.Join(cache, "gograph", "tests")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, nil
	}
	m := &Memory{
		root: root, g: g, options: options, dir: dir,
		byImport: map[string]string{}, imports: map[string][]string{},
		packages: map[string]bool{}, digests: map[string]string{},
	}
	m.filesByDir = map[string][]string{}
	m.literals = map[string][]string{}
	m.vars = map[string]map[string][]string{}
	m.held = map[string][]heldLiteral{}
	for _, file := range g.Files {
		dir := path.Dir(filepath.ToSlash(file.Path))
		m.filesByDir[dir] = append(m.filesByDir[dir], file.Path)
	}
	for _, module := range g.Modules {
		if module.Dir == "." || module.Dir == "" {
			m.modulePath = module.Path
		}
	}
	for _, pkg := range g.Packages {
		m.packages[pkg.Dir] = true
		if pkg.ImportPathBestEffort != "" {
			m.byImport[pkg.ImportPathBestEffort] = pkg.Dir
		}
	}
	seen := map[string]map[string]bool{}
	for _, edge := range g.Imports {
		target, ok := m.byImport[edge.ImportPath]
		if !ok {
			continue
		}
		from := path.Dir(filepath.ToSlash(edge.FromFile))
		if seen[from] == nil {
			seen[from] = map[string]bool{}
		}
		if !seen[from][target] {
			seen[from][target] = true
			m.imports[from] = append(m.imports[from], target)
		}
	}
	if err := m.prepareBase(); err != nil {
		return m, true, err
	}
	return m, true, nil
}

func (m *Memory) prepareBase() error {
	if _, err := os.Lstat(filepath.Join(m.root, "go.work")); err == nil {
		return errors.New("go.work selects modules outside this graph, so test inputs cannot be bounded; no workaround, every selected test runs")
	}
	modData, err := os.ReadFile(filepath.Join(m.root, "go.mod"))
	if err != nil {
		return fmt.Errorf("read go.mod: %w", err)
	}
	for _, line := range strings.Split(string(modData), "\n") {
		if _, target, ok := strings.Cut(line, "=>"); ok {
			target = strings.TrimSpace(target)
			if strings.HasPrefix(target, ".") || strings.HasPrefix(target, "/") {
				return errors.New("go.mod replaces a module with a local directory, so test inputs cannot be bounded; no workaround, every selected test runs")
			}
		}
	}
	version, err := goVersion(m.root)
	if err != nil {
		return err
	}
	m.goVersion = version
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			_, _ = io.WriteString(h, part)
			_, _ = h.Write([]byte{0})
		}
	}
	write(schemaVersion, version, strings.TrimSpace(m.options.GoFlags), fmt.Sprint(m.options.TrustEnv))
	if m.g.Build != nil && m.g.Build.Selection != nil {
		selection := m.g.Build.Selection
		tags := append([]string(nil), selection.BuildTags...)
		if len(m.options.BuildTags) > 0 {
			tags = append([]string(nil), m.options.BuildTags...)
		}
		sort.Strings(tags)
		write("tags", strings.Join(tags, ","), selection.GOOS, selection.GOARCH, fmt.Sprint(selection.CgoEnabled))
	} else {
		return errors.New("the graph records no build selection")
	}
	for _, name := range buildEnvironment {
		value, set := os.LookupEnv(name)
		write("env", name, fmt.Sprint(set), value)
	}
	for _, name := range []string{"go.mod", "go.sum", "vendor"} {
		digest, err := treeDigest(m.root, name, nil)
		if err != nil {
			return err
		}
		write("module", name, digest)
	}
	inputs := append([]string(nil), m.options.Inputs...)
	sort.Strings(inputs)
	for _, input := range inputs {
		clean := filepath.Clean(filepath.FromSlash(input))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("extra input %q must be inside the repository", input)
		}
		digest, err := treeDigest(m.root, clean, nil)
		if err != nil {
			return err
		}
		write("input", filepath.ToSlash(clean), digest)
	}
	m.base = hex.EncodeToString(h.Sum(nil))
	return nil
}

func goVersion(root string) (string, error) {
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Dir = root
	cmd.Env = gitenv.Clean(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env GOVERSION: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// closure returns dir and every in-module package directory it imports,
// transitively, sorted.
func (m *Memory) closure(dir string) []string {
	seen := map[string]bool{dir: true}
	queue := []string{dir}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, imported := range m.imports[next] {
			if !seen[imported] {
				seen[imported] = true
				queue = append(queue, imported)
			}
		}
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

// Key returns the input key of every test of the package in dir (a graph
// package directory) with the given import path, or an error when the key
// cannot see all of the closure's inputs. Package reports which tests the key
// still covers.
func (m *Memory) Key(importPath, dir string) (string, error) {
	p, err := m.Package(importPath, dir)
	if err != nil {
		return "", err
	}
	if len(p.Reasons) > 0 {
		return "", fmt.Errorf("%s (--trust-env accepts them)", p.Explain(5))
	}
	return p.Key, nil
}

// Package returns the input key of the tests of the package in dir (a graph
// package directory) with the given import path, every call in its closure
// whose input the key cannot see, and which tests reach those calls. err
// reports a closure the key cannot bound at all; then no test is remembered.
func (m *Memory) Package(importPath, dir string) (*Package, error) {
	if m.base == "" {
		return nil, errors.New("test memory is unavailable for this module layout")
	}
	dirs := m.closure(dir)
	inClosure := map[string]bool{}
	for _, d := range dirs {
		inClosure[d] = true
	}
	// An in-module import the graph does not hold (an ignored, generated or
	// excluded directory) is code the key cannot see.
	if m.modulePath == "" {
		return nil, errors.New("the graph records no main module, so in-module imports cannot be checked")
	}
	for _, edge := range m.g.Imports {
		if !inClosure[path.Dir(filepath.ToSlash(edge.FromFile))] {
			continue
		}
		if edge.ImportPath != m.modulePath && !strings.HasPrefix(edge.ImportPath, m.modulePath+"/") {
			continue
		}
		if _, ok := m.byImport[edge.ImportPath]; !ok {
			return nil, fmt.Errorf("%s imports %s, which is not in the graph (ignored, generated or excluded); build the graph without excluding it", edge.FromFile, edge.ImportPath)
		}
	}
	p := &Package{}
	if !m.options.TrustEnv {
		p.Reasons = m.reasons(inClosure)
		if err := m.attribute(p, dirs, dir); err != nil {
			return nil, err
		}
	}
	key, err := m.key(importPath, dirs, inClosure)
	if err != nil {
		return nil, err
	}
	p.Key = key
	return p, nil
}

func (m *Memory) key(importPath string, dirs []string, inClosure map[string]bool) (string, error) {
	h := sha256.New()
	write := func(parts ...string) {
		for _, part := range parts {
			_, _ = io.WriteString(h, part)
			_, _ = h.Write([]byte{0})
		}
	}
	write(m.base, importPath)
	for _, d := range dirs {
		digest, ok := m.digests[d]
		if !ok {
			var err error
			digest, err = treeDigest(m.root, filepath.FromSlash(d), m.packages)
			if err != nil {
				return "", err
			}
			m.digests[d] = digest
		}
		write("dir", d, digest)
	}
	// Repository paths the closure names in string literals (a fixture read as
	// "../testdata/x.json") are inputs too, wherever they live.
	extra := map[string]bool{}
	for _, d := range dirs {
		paths, err := m.literalPaths(d)
		if err != nil {
			return "", err
		}
		for _, p := range paths {
			extra[p] = true
		}
	}
	extraPaths := make([]string, 0, len(extra))
	for p := range extra {
		extraPaths = append(extraPaths, p)
	}
	sort.Strings(extraPaths)
	for _, p := range extraPaths {
		digest, ok := m.digests["path:"+p]
		if !ok {
			var err error
			if digest, err = treeDigest(m.root, filepath.FromSlash(p), nil); err != nil {
				return "", err
			}
			m.digests["path:"+p] = digest
		}
		write("path", p, digest)
	}
	var envKeys []string
	seenEnv := map[string]bool{}
	for _, read := range m.g.EnvReads {
		if inClosure[path.Dir(filepath.ToSlash(read.File))] && !seenEnv[read.Key] {
			seenEnv[read.Key] = true
			envKeys = append(envKeys, read.Key)
		}
	}
	sort.Strings(envKeys)
	for _, name := range envKeys {
		value, set := os.LookupEnv(name)
		write("read", name, fmt.Sprint(set), value)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// literalPaths returns the existing repository paths, outside dir, that the Go
// files in dir name as relative-path string literals (resolved from dir, the
// working directory of its tests). The repository root and dir's ancestors are
// left out: naming them says nothing about which files are read.
func (m *Memory) literalPaths(dir string) ([]string, error) {
	if cached, ok := m.literals[dir]; ok {
		return cached, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, file := range m.filesByDir[dir] {
		data, err := os.ReadFile(filepath.Join(m.root, filepath.FromSlash(file)))
		if err != nil {
			return nil, err
		}
		for _, value := range literalPathCandidates(file, data) {
			if !pathLike(value) {
				continue
			}
			resolved := path.Clean(path.Join(dir, filepath.ToSlash(value)))
			if resolved == "." || strings.HasPrefix(resolved, "../") || resolved == ".." || resolved == dir ||
				strings.HasPrefix(dir+"/", resolved+"/") || seen[resolved] {
				continue
			}
			if _, err := os.Lstat(filepath.Join(m.root, filepath.FromSlash(resolved))); err != nil {
				continue
			}
			seen[resolved] = true
			out = append(out, resolved)
		}
	}
	sort.Strings(out)
	m.literals[dir] = out
	return out, nil
}

// literalPathCandidates returns every string literal in file, plus the joined
// value of each filepath.Join or path.Join call whose arguments are all string
// literals (filepath.Join("..", "fixtures", "x.json")).
// It scans tokens only (no parse), to stay cheap on every key.
func literalPathCandidates(name string, data []byte) []string {
	type item struct {
		tok token.Token
		lit string
	}
	var items []item
	var s goscanner.Scanner
	s.Init(token.NewFileSet().AddFile(name, -1, len(data)), data, nil, 0)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		items = append(items, item{tok, lit})
	}
	var out []string
	for i, it := range items {
		switch {
		case it.tok == token.STRING:
			if value, err := strconv.Unquote(it.lit); err == nil {
				out = append(out, value)
			}
		case it.tok == token.IDENT && (it.lit == "filepath" || it.lit == "path") &&
			i+3 < len(items) && items[i+1].tok == token.PERIOD && items[i+2].lit == "Join" && items[i+3].tok == token.LPAREN:
			var parts []string
			for j := i + 4; j < len(items); j += 2 {
				if items[j].tok != token.STRING {
					parts = nil
					break
				}
				value, err := strconv.Unquote(items[j].lit)
				if err != nil {
					parts = nil
					break
				}
				parts = append(parts, filepath.ToSlash(value))
				if j+1 >= len(items) || items[j+1].tok == token.RPAREN {
					break
				}
				if items[j+1].tok != token.COMMA {
					parts = nil
					break
				}
			}
			if len(parts) > 1 {
				out = append(out, path.Join(parts...))
			}
		}
	}
	return out
}

// pathLike reports whether a string literal may be a relative file path.
func pathLike(value string) bool {
	if value == "" || len(value) > 512 || filepath.IsAbs(value) || strings.ContainsAny(value, " \t\n\r%*?<>|\"'`{}$") || strings.Contains(value, "://") {
		return false
	}
	return strings.HasPrefix(value, ".") || strings.Contains(value, "/")
}

// treeDigest hashes the files under root/rel (a file or a directory). In a
// directory it skips .git and .gograph, nested modules, and subdirectories
// that are other graph packages (they count only when imported).
func treeDigest(root, rel string, packages map[string]bool) (string, error) {
	start := filepath.Join(root, rel)
	info, err := os.Lstat(start)
	if errors.Is(err, fs.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", err
	}
	h := sha256.New()
	add := func(name string, mode fs.FileMode, full string) error {
		_, _ = io.WriteString(h, name+"\x00"+mode.Type().String()+"\x00")
		switch {
		case mode.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			_, _ = io.WriteString(h, target)
		case mode.IsRegular():
			file, err := os.Open(full)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(h, file)
			_ = file.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		_, _ = h.Write([]byte{0})
		return nil
	}
	if !info.IsDir() {
		if err := add(filepath.ToSlash(rel), info.Mode(), start); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	err = filepath.WalkDir(start, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name, _ := filepath.Rel(root, full)
		name = filepath.ToSlash(name)
		if entry.IsDir() {
			if full == start {
				return nil
			}
			base := entry.Name()
			if base == ".git" || base == ".gograph" || packages[name] {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(full, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return add(name, info.Mode(), full)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type record struct {
	Schema  string               `json:"schema"`
	Package string               `json:"package"`
	Passed  map[string]time.Time `json:"passed"`
}

func (m *Memory) recordPath(key string) string { return filepath.Join(m.dir, key+recordSuffix) }

func (m *Memory) load(key string) record {
	data, err := os.ReadFile(m.recordPath(key))
	var r record
	if err != nil || json.Unmarshal(data, &r) != nil || r.Schema != schemaVersion {
		return record{Schema: schemaVersion, Passed: map[string]time.Time{}}
	}
	if r.Passed == nil {
		r.Passed = map[string]time.Time{}
	}
	return r
}

// Passed reports whether test passed on inputs with this key.
func (m *Memory) Passed(key, test string) bool {
	_, ok := m.load(key).Passed[test]
	if ok {
		now := time.Now()
		_ = os.Chtimes(m.recordPath(key), now, now)
	}
	return ok
}

// Update records passed tests and forgets failed ones for key, atomically
// under a per-key lock, then keeps the store under its cap.
func (m *Memory) Update(key, importPath string, passed, failed []string) error {
	lock := flock.New(filepath.Join(m.dir, key+".lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil || !locked {
		return fmt.Errorf("lock test memory: %w", errors.Join(err, ctx.Err()))
	}
	defer func() { _ = lock.Unlock() }()
	r := m.load(key)
	r.Package = importPath
	now := time.Now().UTC()
	for _, test := range passed {
		r.Passed[test] = now
	}
	for _, test := range failed {
		delete(r.Passed, test)
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.dir, key+".tmp-*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(tmp.Name())
		return errors.Join(writeErr, closeErr)
	}
	if err := os.Rename(tmp.Name(), m.recordPath(key)); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	_, err = graphstore.Evict(m.dir, maxStoreBytes, map[string]bool{key + recordSuffix: true}, recordSuffix)
	return err
}

// GoVersion is the Go version the keys were computed for.
func (m *Memory) GoVersion() string { return m.goVersion }

// PackageDir maps an import path to its graph package directory.
func (m *Memory) PackageDir(importPath string) (string, bool) {
	dir, ok := m.byImport[importPath]
	return dir, ok
}
