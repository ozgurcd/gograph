package graph

import (
	"compress/gzip"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
)

// Decode reads a complete graph from a bounded stream. Keep encoding/json's
// interpretation of older artifacts without allocating a full input buffer.
func (g *Graph) Decode(r io.Reader) error {
	// Legacy error reporting buffers the entire value before decoding it.
	return jsonv2.UnmarshalRead(r, g, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
}

// DecodeGzip bounds the expanded graph independently of the caller's
// compressed file limit. The extra byte distinguishes EOF at the limit
// from a longer stream whose prefix is valid JSON.
func (g *Graph) DecodeGzip(r io.Reader) error {
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { _ = z.Close() }()
	input := &io.LimitedReader{R: z, N: MaxArtifactBytes + 1}
	err = g.Decode(input)
	if input.N == 0 {
		return fmt.Errorf("expanded graph exceeds %d bytes", MaxArtifactBytes)
	}
	return err
}
