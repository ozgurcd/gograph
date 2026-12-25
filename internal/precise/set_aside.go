package precise

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"

	"github.com/ozgurcd/gograph/internal/graph"
)

// parserRecords are the largest records of a graph that the analysis changes.
type parserRecords struct {
	Calls     []graph.CallEdge `json:"calls"`
	TestEdges []graph.TestEdge `json:"test_edges"`
}

// setAside is a compressed copy of the records a failed analysis restores.
// It takes a fraction of the memory of a second copy of them.
type setAside struct {
	ready chan struct{}
	data  bytes.Buffer
	err   error
}

// setAsideRecords starts copying the records of g, which must not change
// until wait returns.
func setAsideRecords(g *graph.Graph) *setAside {
	records := parserRecords{g.Calls, g.TestEdges}
	copied := &setAside{ready: make(chan struct{})}
	go func() {
		defer close(copied.ready)
		compressor, err := flate.NewWriter(&copied.data, flate.BestSpeed)
		if err == nil {
			err = errors.Join(jsonv2.MarshalWrite(compressor, &records, json.DefaultOptionsV1()), compressor.Close())
		}
		copied.err = err
	}()
	return copied
}

func (copied *setAside) wait() error {
	<-copied.ready
	if copied.err != nil {
		return fmt.Errorf("set the parser's records aside: %w", copied.err)
	}
	return nil
}

func (copied *setAside) restore(g *graph.Graph) error {
	if err := copied.wait(); err != nil {
		return err
	}
	var records parserRecords
	if err := jsonv2.UnmarshalRead(flate.NewReader(&copied.data), &records, json.DefaultOptionsV1()); err != nil {
		return fmt.Errorf("restore the parser's records: %w", err)
	}
	g.Calls, g.TestEdges = records.Calls, records.TestEdges
	return nil
}
