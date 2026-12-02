package parser

import (
	"go/token"
	"testing"
)

func constDigests(t *testing.T, src string) map[string]string {
	t.Helper()
	result, err := ParseSource(token.NewFileSet(), "x.go", []byte(src), "x.go", "example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{}
	for _, sym := range result.Symbols {
		if sym.DeclarationDigest == "" {
			t.Fatalf("%s has no declaration digest", sym.Name)
		}
		digests[sym.Name] = sym.DeclarationDigest
	}
	return digests
}

func TestConstDigestIgnoresUnrelatedGroupSiblings(t *testing.T) {
	base := constDigests(t, "package x\n\nconst (\n\tpermA = 0o600\n\tpermB = 0o644\n)\n\nconst (\n\tLow = iota\n\tMid\n)\n")
	added := constDigests(t, "package x\n\nconst (\n\tpermA = 0o600\n\tpermB = 0o644\n\tpermC = 0o700\n)\n\nconst (\n\tLow = iota\n\tMid\n\tHigh\n)\n")
	for _, name := range []string{"permA", "permB", "Low", "Mid"} {
		if base[name] != added[name] {
			t.Errorf("%s digest changed after appending a sibling", name)
		}
	}

	edited := constDigests(t, "package x\n\nconst (\n\tpermA = 0o600\n\tpermB = 0o640\n)\n\nconst (\n\tLow = iota + 1\n\tMid\n)\n")
	if edited["permA"] != base["permA"] {
		t.Error("permA digest changed after editing only permB")
	}
	if edited["permB"] == base["permB"] {
		t.Error("permB digest did not change after its value changed")
	}
	if edited["Mid"] == base["Mid"] {
		t.Error("an implicit repeat must change when the repeated expression changes")
	}

	inserted := constDigests(t, "package x\n\nconst (\n\tpermA = 0o600\n\tpermB = 0o644\n)\n\nconst (\n\tNone = iota\n\tLow\n\tMid\n)\n")
	if inserted["Mid"] == base["Mid"] {
		t.Error("inserting an earlier iota sibling changes Mid's value and must change its digest")
	}
	if inserted["permA"] != base["permA"] {
		t.Error("permA digest changed although its group did not")
	}
}
