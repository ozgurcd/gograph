// Package graph defines the core data model for the gograph tool.
package graph

import "time"

// Version is the schema version written into graph.json.
// v2: symbol IDs use module-rooted import paths (e.g. "github.com/org/repo/pkg::Symbol")
//
//	instead of relative file paths ("internal/pkg/file.go::Symbol").
//	This makes IDs stable across file renames within the same package.
//
// Optional v2 fields remain additive at the JSON wire level. Newer readers
// normalize missing precision to AST-only, missing columns to line-only
// locations, and missing synthetic markers to ordinary source calls. Older v2
// readers can decode new graphs, but do not understand the presentation-only
// semantics of additional synthetic forwarding records and may count or show
// them as ordinary edges. Content digests, cache/provenance markers, and reuse
// counters are also additive; missing cache markers simply disable reuse.
const Version = "2"

// CurrentSourcePolicyVersion identifies graphs built after repository source
// reads became confined and descendant source symlinks were excluded. Graphs
// without the exact current marker may contain data derived from files outside
// the indexed repository or use an unknown future policy and must be rebuilt
// before they are queried.
const CurrentSourcePolicyVersion = 2

// CurrentAnalysisCacheVersion identifies graphs whose file-level records can
// be decomposed back into parser output and safely reused by an incremental
// build. Bump this whenever parser/precise provenance changes.
const CurrentAnalysisCacheVersion = 20

// CurrentWorkspaceFactsVersion identifies repository graphs that carry the
// local module and interaction facts required by workspace resolution. It is
// independent of the repository graph wire version so existing repository
// consumers continue to accept additive graph-v2 fields.
const CurrentWorkspaceFactsVersion = 2

// Graph is the top-level data structure written to .gograph/graph.json.
type Graph struct {
	Version         string            `json:"version"`
	GeneratedAt     time.Time         `json:"generated_at"`
	Root            string            `json:"root"`
	Packages        []PackageNode     `json:"packages"`
	Files           []FileNode        `json:"files"`
	Symbols         []SymbolNode      `json:"symbols"`
	Imports         []ImportEdge      `json:"imports"`
	Calls           []CallEdge        `json:"calls"`
	EnvReads        []EnvRead         `json:"env_reads"`
	VariableUses    []VariableUse     `json:"variable_uses,omitempty"`
	FieldUses       []FieldUse        `json:"field_uses,omitempty"`
	Dependencies    []Dependency      `json:"dependencies"`
	Modules         []ModuleNode      `json:"modules,omitempty"`
	Routes          []HTTPRoute       `json:"routes,omitempty"`
	RouteCandidates []HTTPRoute       `json:"route_candidates,omitempty"`
	SQLs            []SQLEdge         `json:"sqls,omitempty"`
	Errors          []ErrorEdge       `json:"errors,omitempty"`
	Concurrency     []ConcurrencyNode `json:"concurrency,omitempty"`
	TestEdges       []TestEdge        `json:"test_edges,omitempty"`
	Implements      []ImplementsEdge  `json:"implements,omitempty"`
	Mutations       []MutationEdge    `json:"mutations,omitempty"`
	Literals        []LiteralEdge     `json:"literals,omitempty"`
	HTTPCalls       []HTTPCallEdge    `json:"http_calls,omitempty"`
	FlowFunctions   FlowRecords       `json:"flow_functions,omitempty"`
	Baseline        *GraphBaseline    `json:"baseline,omitempty"`
	Build           *BuildMetadata    `json:"build,omitempty"`
	// MakeCalls are make(...) calls whose size or capacity is not a literal,
	// len()/cap() or arithmetic of those (the unbounded_make check).
	MakeCalls []MakeCall `json:"make_calls,omitempty"`
	// Subtests are t.Run subtests with a literal name, per test function.
	Subtests []Subtest `json:"subtests,omitempty"`
	// TypeRefs are type spellings used in expressions that no signature,
	// field or literal records: type assertions and type switch cases.
	TypeRefs []TypeRef `json:"type_refs,omitempty"`
	// InactiveFiles are Go files of an indexed package that the build
	// context's constraints leave out (another GOOS or GOARCH, cgo, tags).
	// Only their declarations are kept: they are found by name, never by
	// call graph, test selection or impact.
	InactiveFiles []InactiveFile `json:"inactive_files,omitempty"`
	// TemplateCalls are methods named by constant text/template or
	// html/template text. Only precise builds record them, and only test
	// selection follows them.
	TemplateCalls []TemplateCall `json:"template_calls,omitempty"`
	// UnfollowedCalls are places where code outside the call graph may call
	// repository methods. Test selection follows the callback kind and warns
	// about the others; no other query treats them as calls. Only precise
	// graphs record them.
	UnfollowedCalls []UnfollowedCall `json:"unfollowed_calls,omitempty"`

	// omittedFlow counts the flow functions that DecodeSections left out.
	omittedFlow int
}

// TemplateCall links the declaration that holds a constant template text (a
// function, or a package-level variable) to a repository method the text
// names on the data the template may be executed with. The template package
// makes the call through reflection, and only when the branch naming it runs.
type TemplateCall struct {
	FromSymbolID string `json:"from"`
	ToSymbolID   string `json:"to"`
	File         string `json:"file"`
	Line         int    `json:"line"`
}

// UnfollowedCall is one place from which repository methods may be called
// without a recorded call edge.
type UnfollowedCall struct {
	// Kind is external (a value handed to a function outside the
	// repository), reflection, template, callback (a function kept in the
	// package-level variable Detail names) or generic (a call through a type
	// parameter whose type arguments are not all known). An implementers
	// record is no place: it lists once, under the name in Method, the Targets that other
	// records refer to by that name.
	Kind           string `json:"kind"`
	CallerSymbolID string `json:"caller"`
	File           string `json:"file"`
	Line           int    `json:"line"`
	// Detail names the function called or the reason, for display.
	Detail string `json:"detail"`
	// Targets are the symbol IDs that may be called, or names of
	// implementers records.
	Targets []string `json:"targets,omitempty"`
	// AnyMethod is set when the receiver is unknown: every exported method
	// may be called, or every one named Method.
	AnyMethod bool   `json:"any_method,omitempty"`
	Method    string `json:"method,omitempty"`
}

// Kinds of UnfollowedCall.
const (
	UnfollowedExternal     = "external"
	UnfollowedReflection   = "reflection"
	UnfollowedTemplate     = "template"
	UnfollowedCallback     = "callback"
	UnfollowedGeneric      = "generic"
	UnfollowedImplementers = "implementers"
)

// InactiveFile is one Go file excluded by build constraints, with the
// declarations it would contribute on its own platform.
type InactiveFile struct {
	Path          string `json:"path"`
	PackageName   string `json:"package_name"`
	ContentDigest string `json:"content_digest"`
	// Constraint is the file's //go:build expression, or the GOOS/GOARCH its
	// file name selects (for example "linux").
	Constraint string       `json:"constraint"`
	Symbols    []SymbolNode `json:"symbols,omitempty"`
}

// VariableUse identifies a reference to a repository package-level variable.
// Precise analysis resolves the object, excluding shadowing local variables.
type VariableUse struct {
	SymbolID    string `json:"symbol_id"`
	PackageName string `json:"package_name"`
	Name        string `json:"name"`
	Function    string `json:"function"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Column      int    `json:"column"`
}

// FieldUse is a type-checked access to a struct field. TypeName and Package
// name the struct that declares the field, so promoted fields are attributed
// to their embedded struct. Access is read, write, address, or literal (a
// keyed composite-literal element). Precise builds record field uses; AST-only
// graphs have none.
type FieldUse struct {
	TypeName string `json:"type_name"`
	Package  string `json:"package,omitempty"`
	Field    string `json:"field"`
	Access   string `json:"access"`
	Function string `json:"function,omitempty"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
}

// ModuleNode records a Go module owned by the repository graph. Workspace
// resolution uses this inventory instead of trusting module identities from a
// workspace manifest. Dir is repository-relative and is "." for the root
// module.
type ModuleNode struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Dir  string `json:"dir"`
}

// BuildMetadata records whether source selection completed without warnings,
// every selected source file contributed to the graph, and the requested
// precision outcome. AST completeness and precision are independent: a
// complete AST graph may have PrecisionFallback when optional type-checked
// enrichment could not run.
type BuildMetadata struct {
	ScannedFiles int           `json:"scanned_files"`
	ParsedFiles  int           `json:"parsed_files"`
	Complete     bool          `json:"complete"`
	Precision    PrecisionMode `json:"precision,omitempty"`
	// SourcePolicyVersion is a security trust marker, independent of the graph
	// schema version. Missing and non-current values are intentionally not trusted.
	SourcePolicyVersion int `json:"source_policy_version,omitempty"`
	// AnalysisCacheVersion guards reuse of serialized file-level analysis.
	// Missing and non-current values force a complete parser rebuild.
	AnalysisCacheVersion int `json:"analysis_cache_version,omitempty"`
	// WorkspaceFactsVersion guards use as a member of a federated workspace.
	// Repository-only queries do not require this marker.
	WorkspaceFactsVersion int `json:"workspace_facts_version,omitempty"`
	// ReusedFiles is the number of selected files restored from the previous
	// graph without reparsing. RebuiltPackages counts package directories whose
	// selected files were reparsed together.
	ReusedFiles     int `json:"reused_files,omitempty"`
	RebuiltPackages int `json:"rebuilt_packages,omitempty"`
	// BuildContextFingerprint hashes effective build and module-selection
	// inputs, including nested module boundaries. The historical JSON field
	// name is retained for schema-v2 compatibility.
	BuildContextFingerprint string `json:"build_context_fingerprint,omitempty"`
	// BuildContextInputs records the named inputs behind
	// BuildContextFingerprint for diagnostics only, so a stale context can
	// name what changed. Absent on graphs built before this field existed.
	BuildContextInputs map[string]string `json:"build_context_inputs,omitempty"`
	// Selection reproduces Go file selection for declaration comparisons without
	// trusting serialized roots, environment values, or filesystem callbacks.
	Selection *BuildSelection `json:"selection,omitempty"`
	// SourceFingerprint binds the graph to exact selected source and recognized
	// build-selection metadata bytes without depending on repository location.
	SourceFingerprint string `json:"source_fingerprint,omitempty"`
	// TestCallResolution records how test call targets were attributed. AST
	// graphs retain parser-only selector spelling; precise graphs make a
	// separate, non-fatal typed pass over test packages so a test selector can
	// bind to an exact repository symbol without making test compilation a
	// prerequisite for production precision.
	TestCallResolution TestCallResolutionMode `json:"test_call_resolution,omitempty"`
	Failures           []BuildFailure         `json:"failures,omitempty"`
	Warnings           []string               `json:"warnings,omitempty"`
	// InactiveIndexed is set when the build recorded InactiveFiles; graphs
	// built before that are refreshed once when inactive files exist.
	InactiveIndexed bool `json:"inactive_indexed,omitempty"`
	// NestedModules are repository-relative directories with their own
	// go.mod that this graph does not contain; each needs its own build.
	NestedModules []string `json:"nested_modules,omitempty"`
}

type TestCallResolutionMode string

const (
	TestCallResolutionAST     TestCallResolutionMode = "ast_heuristic"
	TestCallResolutionTyped   TestCallResolutionMode = "typed_complete"
	TestCallResolutionPartial TestCallResolutionMode = "typed_partial"
)

// EffectiveTestCallResolution normalizes legacy graph metadata to the
// parser-only behavior those artifacts actually contain.
func (m *BuildMetadata) EffectiveTestCallResolution() TestCallResolutionMode {
	if m == nil {
		return TestCallResolutionAST
	}
	switch m.TestCallResolution {
	case TestCallResolutionTyped, TestCallResolutionPartial:
		return m.TestCallResolution
	default:
		return TestCallResolutionAST
	}
}

// UsesCurrentSourcePolicy reports whether a graph was built with the current
// repository-source confinement policy.
func (g *Graph) UsesCurrentSourcePolicy() bool {
	return g != nil && g.Build != nil && g.Build.SourcePolicyVersion == CurrentSourcePolicyVersion
}

// PrecisionMode records both the requested analysis strength and its outcome.
// The zero value is reserved for graph.json files written before precision
// metadata existed; EffectivePrecision treats those legacy graphs as AST-only.
type PrecisionMode string

const (
	// PrecisionAST is the normal parser-only graph produced without --precise.
	PrecisionAST PrecisionMode = "ast"
	// PrecisionPrecise means type-checked CHA/SSA enrichment completed.
	PrecisionPrecise PrecisionMode = "precise"
	// PrecisionFallback means precise enrichment was requested but failed, so
	// the AST graph was retained. The request is durable: refreshers should try
	// precise enrichment again after source changes because the edit may fix the
	// type-checking failure.
	PrecisionFallback PrecisionMode = "precise_fallback"
)

// EffectivePrecision normalizes legacy or unrecognized metadata to AST-only.
// Older graph files cannot prove that precise enrichment was requested, so the
// backward-compatible and deterministic policy is to preserve AST behavior.
func (m *BuildMetadata) EffectivePrecision() PrecisionMode {
	if m == nil {
		return PrecisionAST
	}
	switch m.Precision {
	case PrecisionPrecise, PrecisionFallback:
		return m.Precision
	case PrecisionAST, "":
		return PrecisionAST
	default:
		return PrecisionAST
	}
}

// PreciseRequested reports whether future in-memory refreshes should attempt
// precise enrichment. A fallback still represents an explicit precise request.
func (m *BuildMetadata) PreciseRequested() bool {
	mode := m.EffectivePrecision()
	return mode == PrecisionPrecise || mode == PrecisionFallback
}

type BuildFailure struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

// GraphBaseline stores metrics from the previous build for gate comparisons.
type GraphBaseline struct {
	OrphanCount   int `json:"orphan_count"`
	CouplingEdges int `json:"coupling_edges"`
}

// MutationEdge represents a mutation of a struct field. Two kinds:
//
//	Direct  — Via is empty. The function contains a literal assignment to
//	          a selector like  s.field = x  or  *p = v . This is the
//	          original behaviour (Function/Field/File/Line).
//
//	Indirect — Via is set. The function calls a *method* known to mutate
//	           its receiver, and the call site's receiver was a field
//	           selector on the enclosing function's own receiver
//	           (e.g.  s.counter.Increment()  where Increment() writes
//	           to counter's internal state). Via holds the bare name of
//	           the mutating method ("Increment"), so the output can show
//	           "field 'counter' mutated via Increment at line 12" — the
//	           caller can tell apart direct assignments from indirect
//	           mutations through wrapper APIs (atomic.*, sync.Map, etc.).
//
// File/Line always point at the mutation site itself, not at the method
// definition. Indirect mutations are populated by the precise/SSA pass;
// non-precise builds only see direct assignments.
type MutationEdge struct {
	Field    string `json:"field"`
	TypeName string `json:"type_name,omitempty"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Via      string `json:"via,omitempty"`
	// Precise marks an edge introduced by type-checked enrichment rather than
	// the parser. It lets incremental builds recover the parser-only base.
	Precise bool `json:"precise,omitempty"`
}

// LiteralEdge records a composite-literal initialization site for a named struct
// (e.g., User{Name: "foo"}). Essential for finding every site that breaks when a
// required field is added to or removed from a struct.
type LiteralEdge struct {
	TypeName string `json:"type_name"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// HTTPCallEdge represents a detected HTTP client call (net/http).
type HTTPCallEdge struct {
	SourceFile     string   `json:"sourceFile"`
	SourceLine     int      `json:"sourceLine"`
	FunctionName   string   `json:"functionName"`
	Method         string   `json:"method"`
	URL            string   `json:"url"`
	StaticSegments []string `json:"staticSegments"`
	HasDynamic     bool     `json:"hasDynamic"`
	// URLBase is a lexical expression or env:KEY, never a runtime value.
	URLBase         string `json:"urlBase,omitempty"`
	URLSuffix       string `json:"urlSuffix,omitempty"`
	URLSuffixStatic bool   `json:"urlSuffixStatic,omitempty"`
	// RequestOnly records construction without proof of dispatch.
	RequestOnly bool `json:"requestOnly,omitempty"`
}

// MakeCall is a make(Type, size[, capacity]) whose size expression Size may
// be unbounded; Idents are the identifiers it depends on (outside len/cap),
// which the check treats as bounded only when they are package constants.
type MakeCall struct {
	Function string   `json:"function"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Type     string   `json:"type"`
	Size     string   `json:"size"`
	Idents   []string `json:"idents,omitempty"`
}

// Subtest is one t.Run("name", func(t *testing.T){...}) inside a test
// function. Path is the subtest's name below the test as go test reports it
// (nested subtests joined by "/", spaces rewritten to "_"); Dynamic marks a
// t.Run whose name is not a string literal (Path is then empty).
type Subtest struct {
	TestID   string `json:"test_id"`
	TestName string `json:"test_name"`
	Path     string `json:"path,omitempty"`
	Dynamic  bool   `json:"dynamic,omitempty"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	EndLine  int    `json:"end_line"`
}

// TypeRef is a lexical type spelling inside a function body: x.(T) is a
// "type_assertion", a type switch case is a "type_switch".
type TypeRef struct {
	TypeName string `json:"type_name"`
	Context  string `json:"context"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// FlowFunction contains the compact, AST-derived facts used by security-flow
// queries. Facts are stored instead of final findings so query-time sanitizer
// policies can be changed without rebuilding graph.json.
type FlowFunction struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	File   string          `json:"file"`
	Params []FlowParameter `json:"params,omitempty"`
	Facts  []FlowFact      `json:"facts,omitempty"`
}

type FlowParameter struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// FlowFact is one operation in a function's path-insensitive taint model.
// Kind is source, transfer, call, return, or sink. Return and multi-result call
// targets use :N suffixes so status/error values do not contaminate data values.
type FlowFact struct {
	Kind       string     `json:"kind"`
	Target     string     `json:"target,omitempty"`
	Inputs     []string   `json:"inputs,omitempty"`
	Arguments  [][]string `json:"arguments,omitempty"`
	Callee     string     `json:"callee,omitempty"`
	SourceKind string     `json:"source_kind,omitempty"`
	SinkKind   string     `json:"sink_kind,omitempty"`
	// ParameterOnly marks a process sink whose program is a constant
	// non-shell literal, so only its arguments can carry a value.
	ParameterOnly bool   `json:"parameter_only,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Line          int    `json:"line"`
	Column        int    `json:"column,omitempty"`
}

// ImplementsEdge records absolute proof that a concrete type implements an interface.
type ImplementsEdge struct {
	Interface   string `json:"interface"`
	Concrete    string `json:"concrete"`
	InterfaceID string `json:"interface_id,omitempty"`
	ConcreteID  string `json:"concrete_id,omitempty"`
}

// SQLEdge represents an extracted SQL query.
type SQLEdge struct {
	Query          string        `json:"query"`
	Function       string        `json:"function"`
	File           string        `json:"file"`
	Line           int           `json:"line"`
	Verb           string        `json:"verb,omitempty"`
	Access         string        `json:"access,omitempty"`
	Classification string        `json:"classification,omitempty"`
	Tables         []SQLTableRef `json:"tables,omitempty"`
}

type SQLTableRef struct {
	Name   string `json:"name"`
	Access string `json:"access"`
}

// ErrorEdge represents an extracted error message or panic.
type ErrorEdge struct {
	Message  string `json:"message"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// ConcurrencyNode represents a concurrency primitive found in code.
// Kind is one of: "goroutine", "channel_send", "mutex_lock",
// "mutex_unlock", "rwmutex_lock", "rwmutex_unlock", "waitgroup_add",
// "waitgroup_wait", "once_do".
type ConcurrencyNode struct {
	Kind     string `json:"kind"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Detail   string `json:"detail,omitempty"`
}

// TestEdge links a *testing.T test function to the symbols it exercises.
type TestEdge struct {
	TestFunc string `json:"test_func"`
	Target   string `json:"target"` // parser spelling of the callee expression
	// QualifierType is the lexical receiver root type; see CallEdge.QualifierType.
	QualifierType  string         `json:"qualifier_type,omitempty"`
	TargetSymbolID string         `json:"target_symbol_id,omitempty"`
	Resolution     CallResolution `json:"resolution,omitempty"`
	File           string         `json:"file"`
	Line           int            `json:"line"`
	Column         int            `json:"column,omitempty"`
	// Precise marks additional typed targets that do not correspond one-to-one
	// with a parser-owned edge. Incremental builds must not restore these as AST
	// input or interface dispatch targets multiply on every rebuild.
	Precise bool `json:"precise,omitempty"`
}

// Dependency represents a go.mod dependency.
type Dependency struct {
	Module  string `json:"module"`
	Version string `json:"version"`
}

// HTTPRoute represents an HTTP REST endpoint found in the AST.
type HTTPRoute struct {
	UnresolvedPath     bool `json:"unresolved_path,omitempty"`
	ReceiverVerified   bool `json:"receiver_verified,omitempty"`
	ReceiverUnresolved bool `json:"receiver_unresolved,omitempty"`
	Column             int  `json:"column,omitempty"`
	// ReturnedHandler is a precise, statically known factory result. Handler
	// retains the factory spelling so existing route selectors remain valid.
	ReturnedHandler *RouteHandler `json:"returned_handler,omitempty"`
	Method          string        `json:"method"`
	Path            string        `json:"path"`
	Handler         string        `json:"handler"`
	// InlineBody holds the rendered source of an anonymous handler function.
	// Populated only when the handler is a *ast.FuncLit (closure), empty otherwise.
	// Captured at build time via go/printer — no file I/O needed at query time.
	InlineBody string `json:"inline_body,omitempty"`
	// DynamicHandler is true when the handler argument is a factory call (e.g.,
	// promhttp.Handler(), authMiddleware()) whose concrete type cannot be
	// statically resolved by AST analysis. The route path is accurate; the
	// handler field contains the factory call name as a best-effort label.
	// Agents should not report these routes as "missed" — they ARE recorded,
	// but the handler cannot be linked to a specific named symbol.
	DynamicHandler bool   `json:"dynamic_handler,omitempty"`
	File           string `json:"file"`
	Line           int    `json:"line"`
}

type RouteHandler struct {
	Name     string     `json:"name"`
	File     string     `json:"file"`
	Line     int        `json:"line"`
	Body     string     `json:"body"`
	Calls    []CallEdge `json:"calls,omitempty"`
	SQLs     []SQLEdge  `json:"sqls,omitempty"`
	EnvReads []EnvRead  `json:"env_reads,omitempty"`
}

// PackageNode represents a Go package found in the repository.
type PackageNode struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	ImportPathBestEffort string   `json:"import_path_best_effort"`
	Dir                  string   `json:"dir"`
	Files                []string `json:"files"`
}

// FileNode represents a single .go source file.
type FileNode struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	PackageName string `json:"package_name"`
	Lines       int    `json:"lines"`
	Generated   bool   `json:"generated"`
	// ContentDigest is the SHA-256 digest of the exact source bytes parsed into
	// this file node. It drives freshness checks and safe incremental reuse.
	ContentDigest string `json:"content_digest,omitempty"`
}

// SymbolKind categorises a symbol.
type SymbolKind string

const (
	KindFunction  SymbolKind = "function"
	KindMethod    SymbolKind = "method"
	KindStruct    SymbolKind = "struct"
	KindInterface SymbolKind = "interface"
	KindVar       SymbolKind = "var"
	KindConst     SymbolKind = "const"
	// KindType covers type declarations whose underlying type is neither a
	// struct nor an interface: type aliases (type Foo = Bar), named
	// primitives (type StatusCode int), function types
	// (type HandlerFunc func(...)), channel/map/slice types, etc.
	// Without this, those declarations were silently dropped from the
	// symbol table and became invisible to query/node/public/usages.
	KindType SymbolKind = "type"
)

// SymbolNode represents a named function, method, struct, interface, type,
// variable, or constant.
type SymbolNode struct {
	// DeclarationDigest fingerprints declaration tokens independently of line
	// positions and formatting. Empty on artifacts built before this feature.
	DeclarationDigest string            `json:"declaration_digest,omitempty"`
	ID                string            `json:"id"`
	Kind              SymbolKind        `json:"kind"`
	Name              string            `json:"name"`
	Receiver          string            `json:"receiver,omitempty"`
	PackageName       string            `json:"package_name"`
	File              string            `json:"file"`
	Line              int               `json:"line"`
	EndLine           int               `json:"end_line"`
	Doc               string            `json:"doc,omitempty"`
	Signature         string            `json:"signature,omitempty"`
	MethodSignature   string            `json:"method_signature,omitempty"`
	InterfaceMethods  map[string]string `json:"interface_methods,omitempty"`
	// DeclaredInterfaceMethods retains parser-owned declarations before precise
	// enrichment adds methods inherited through embedded interfaces.
	DeclaredInterfaceMethods map[string]string `json:"declared_interface_methods,omitempty"`
	StructFields             []StructField     `json:"struct_fields,omitempty"`
	EmbeddedStructs          []string          `json:"embedded_structs,omitempty"`
	Arity                    int               `json:"arity,omitempty"`
	// Value is a constant's declared expression, "[Type ]= expr"; empty for
	// other kinds and on artifacts built before this field existed.
	Value string `json:"value,omitempty"`
}

// StructField represents a field inside a struct.
type StructField struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Tag  string `json:"tag,omitempty"`
}

// CallEdge records a call expression found inside a function/method body.
type CallEdge struct {
	CallerSymbolID string `json:"caller_symbol_id"`
	CallerName     string `json:"caller_name"`
	CalleeRaw      string `json:"callee_raw"`
	// CalleeSymbolID is the *resolved* fully-qualified symbol ID of the
	// callee (e.g. "github.com/foo/bar/internal/auth::(*Service).Validate"),
	// populated by the precise/CHA pass when type info resolves a possible
	// call target. A dynamic interface invocation is represented by parallel
	// CallEdges with identical source provenance and one CalleeSymbolID per
	// valid in-repository CHA target. Empty when:
	//   - gograph was built without --precise
	//   - the callee is in stdlib or a non-source package the type-checker
	//     didn't load
	//   - the dynamic call target is unresolved or outside the repository
	// Consumers should prefer CalleeSymbolID for exact symbol matching
	// (eliminates the (*A).M vs (*B).M name-conflation footgun) and fall
	// back to CalleeRaw for legacy or unresolvable edges.
	CalleeSymbolID string `json:"callee_symbol_id,omitempty"`
	// QualifierType is the parser's lexically known type ("T" or "pkg.T") of
	// the root identifier of a method call's receiver chain: x in x.f.M().
	// Empty when the receiver is not an identifier chain or its type is not
	// spelled in the function. AST matching uses it to reject same-name
	// methods of a different receiver type.
	QualifierType string `json:"qualifier_type,omitempty"`
	File          string `json:"file"`
	Line          int    `json:"line"`
	Column        int    `json:"column,omitempty"`
	// Synthetic marks an identity-only forwarding edge introduced by precise
	// analysis for an SSA method wrapper. It has no source call site and is
	// retained for graph traversal/reachability only; presentation layers must
	// not report it as a file:line invocation.
	Synthetic bool `json:"synthetic,omitempty"`
	// Precise marks a call introduced by type-checked enrichment. Parser calls
	// remain false, even when precise analysis resolves their CalleeSymbolID.
	Precise bool `json:"precise,omitempty"`
	// Resolution records whether precise analysis established a static target,
	// a CHA possible target, or a synthetic wrapper edge. It prevents consumers
	// from mistaking a possible interface dispatch target for runtime certainty.
	Resolution CallResolution `json:"resolution,omitempty"`
	// ReturnUsage describes how the caller consumes the return value.
	// Values: "discarded", "assigned", "partially_ignored", "returned",
	//         "goroutine", "deferred", "" (nested/passed as argument).
	ReturnUsage string `json:"return_usage,omitempty"`
	// Potential marks a best-effort function value found in a call argument or
	// assignment. BuildGraph resolves these candidates against repository
	// function and method symbols before serializing the graph.
	Potential bool `json:"-"`
	// FunctionValue marks a function or method named as a value: passed as an
	// argument, assigned, stored or returned. It may share the position of the
	// call that receives it, so that call's target is never its target.
	FunctionValue bool `json:"function_value,omitempty"`
}

type CallResolution string

const (
	CallResolutionStatic    CallResolution = "resolved_static"
	CallResolutionCHA       CallResolution = "cha_possible_target"
	CallResolutionSynthetic CallResolution = "synthetic_wrapper"
	// CallResolutionFuncValue marks a call the type checker proves is a call
	// through a function value (a func-typed field, variable or parameter),
	// not a call of a declared function or method, or an interface call that
	// no repository type can receive. It never matches a declaration by name; the function values stored there are recorded as
	// references where they are assigned.
	CallResolutionFuncValue CallResolution = "func_value"
)

// ImportEdge records an import statement in a file.
type ImportEdge struct {
	FromFile    string `json:"from_file"`
	FromPackage string `json:"from_package"`
	ImportPath  string `json:"import_path"`
	Alias       string `json:"alias,omitempty"`
}

// EnvRead records a detected environment variable read.
type EnvRead struct {
	Precise  bool   `json:"precise,omitempty"`
	Key      string `json:"key"`
	Accessor string `json:"accessor"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Function string `json:"function,omitempty"`
}
