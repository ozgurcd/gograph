package parser

import (
	"go/token"
	"testing"
)

func TestEnvReadResolvesConstantNamesButNotVariables(t *testing.T) {
	src := "package p\n\nimport \"os\"\n\nconst prefix = \"APP_\"\nconst Name = prefix + `MODE`\n\nvar mutable = \"APP_VAR\"\n\nfunc F() {\n\t_ = os.Getenv(Name)\n\t_ = os.Getenv((\"APP_\" + \"LIT\"))\n\t_, _ = os.LookupEnv(mutable)\n\t_ = os.Getenv(`APP_RAW`)\n}\n"
	result, err := ParseSource(token.NewFileSet(), "p.go", []byte(src), "p.go", "example.com/p")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, read := range result.Env {
		keys[read.Key] = true
	}
	for _, want := range []string{"APP_MODE", "APP_LIT", "APP_RAW"} {
		if !keys[want] {
			t.Errorf("missing env read %s in %v", want, keys)
		}
	}
	if keys["APP_VAR"] || len(keys) != 3 {
		t.Errorf("a variable name must not be keyed: %v", keys)
	}
}
