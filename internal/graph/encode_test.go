package graph

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestEncodeMatchesMarshal(t *testing.T) {
	g := &Graph{
		Version:     Version,
		GeneratedAt: time.Unix(1, 2).UTC(),
		Root:        "/tmp/<a> & \u2028 \xff",
		Symbols:     []SymbolNode{{ID: "p::T", InterfaceMethods: map[string]string{"B": "func()", "A": "func(<-chan int)"}}},
		Calls:       make([]CallEdge, 5000),
	}
	for i := range g.Calls {
		g.Calls[i] = CallEdge{CallerSymbolID: "p::F", CalleeRaw: "a<b>&c", Line: i}
	}
	want, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := g.Encode(&got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatal("streamed graph differs from json.Marshal")
	}
}
