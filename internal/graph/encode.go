package graph

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
)

// Encode writes the graph to w exactly as json.Marshal encodes it, without
// holding the encoded text in memory.
func (g *Graph) Encode(w io.Writer) error {
	return jsonv2.MarshalWrite(w, g, json.DefaultOptionsV1())
}
