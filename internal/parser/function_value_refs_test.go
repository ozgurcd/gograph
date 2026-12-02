package parser

import (
	"go/token"
	"sort"
	"strings"
	"testing"
)

func TestFunctionValuesInReturnVarAndSendAreReferences(t *testing.T) {
	src := `package x

type launcher struct{ start func() error }

func startWeb() error  { return nil }
func handler() error   { return nil }
func onReady() error   { return nil }
func viaCall() error   { return nil }
func wrap(f func() error) launcher { return launcher{} }

func viaReturn() launcher { return launcher{start: startWeb} }
func viaVar() func() error {
	var h = handler
	return h
}
func viaSend(ready chan func() error) { ready <- onReady }
func viaCallArg() launcher { return wrap(viaCall) }
`
	result, err := ParseSource(token.NewFileSet(), "x.go", []byte(src), "x.go", "example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, call := range result.Calls {
		if call.Potential {
			got[call.CallerName] = append(got[call.CallerName], call.CalleeRaw)
		}
	}
	want := map[string]string{
		"viaReturn":  "startWeb",
		"viaVar":     "handler",
		"viaSend":    "onReady",
		"viaCallArg": "viaCall",
	}
	for caller, callee := range want {
		refs := got[caller]
		sort.Strings(refs)
		if strings.Join(refs, ",") != callee {
			t.Errorf("%s function-value references = %v, want exactly [%s]", caller, refs, callee)
		}
	}
}
