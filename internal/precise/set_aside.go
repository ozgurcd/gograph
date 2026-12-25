package precise

import (
	"bufio"
	"compress/flate"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// setAside is a compressed copy of records that are not needed for a while.
// It takes a small fraction of their memory.
type setAside[T any] struct {
	ready chan struct{}
	count int
	data  *scratch
	err   error
}

// setAsideRecords starts copying records, which must not change until wait
// returns. The copy goes to a temporary file if disk is set and it fits.
func setAsideRecords[T any](records []T, disk bool) *setAside[T] {
	copied := &setAside[T]{ready: make(chan struct{}), count: len(records)}
	go func() {
		defer close(copied.ready)
		if copied.err = copied.write(records, disk); copied.err != nil && disk {
			copied.data.close()
			copied.err = copied.write(records, false)
		}
	}()
	return copied
}

func (copied *setAside[T]) write(records []T, disk bool) error {
	copied.data = newScratch(disk)
	buffered := bufio.NewWriterSize(copied.data, 1<<16)
	compressor, err := flate.NewWriter(buffered, flate.BestSpeed)
	if err != nil {
		return err
	}
	return errors.Join(jsonv2.MarshalWrite(compressor, records, json.DefaultOptionsV1()), compressor.Close(), buffered.Flush())
}

// close gives the copy up.
func (copied *setAside[T]) close() {
	<-copied.ready
	copied.data.close()
}

func (copied *setAside[T]) wait() error {
	<-copied.ready
	if copied.err != nil {
		return fmt.Errorf("set records aside: %w", copied.err)
	}
	return nil
}

// each decodes the records one by one. It stops at an error, which failed
// then holds.
func (copied *setAside[T]) each(failed *error) iter.Seq[T] {
	return func(yield func(T) bool) {
		if *failed = copied.wait(); *failed != nil || copied.count == 0 {
			return
		}
		decoder := jsontext.NewDecoder(flate.NewReader(copied.data.reader()), json.DefaultOptionsV1())
		if _, *failed = decoder.ReadToken(); *failed != nil {
			return
		}
		for range copied.count {
			var record T
			if *failed = jsonv2.UnmarshalDecode(decoder, &record); *failed != nil {
				*failed = fmt.Errorf("restore records: %w", *failed)
				return
			}
			if !yield(record) {
				return
			}
		}
	}
}

func (copied *setAside[T]) all() ([]T, error) {
	if copied.count == 0 {
		return nil, copied.wait()
	}
	records := make([]T, 0, copied.count)
	var err error
	for record := range copied.each(&err) {
		records = append(records, record)
	}
	return records, err
}

// calledRecords are the largest records of a graph that the analysis changes.
type calledRecords struct {
	calls     *setAside[graph.CallEdge]
	testEdges *setAside[graph.TestEdge]
	symbols   *setAside[graph.SymbolNode]
	testCalls int // number of the calls in test files
}

// setCallsAside moves the calls, test edges and symbols out of g. Other graphs that
// share them must not change them until wait returns.
func setCallsAside(g *graph.Graph, disk bool) *calledRecords {
	records := &calledRecords{calls: setAsideRecords(g.Calls, disk), testEdges: setAsideRecords(g.TestEdges, disk), symbols: setAsideRecords(g.Symbols, disk)}
	for index := range g.Calls {
		if inTestFile(&g.Calls[index]) {
			records.testCalls++
		}
	}
	g.Calls, g.TestEdges, g.Symbols = nil, nil, nil
	return records
}

func (records *calledRecords) wait() error {
	return errors.Join(records.calls.wait(), records.testEdges.wait(), records.symbols.wait())
}

func (records *calledRecords) close() {
	records.calls.close()
	records.testEdges.close()
	records.symbols.close()
}

func (records *calledRecords) restore(g *graph.Graph) error {
	calls, callsErr := records.calls.all()
	testEdges, testsErr := records.testEdges.all()
	symbols, symbolsErr := records.symbols.all()
	g.Calls, g.TestEdges, g.Symbols = calls, testEdges, symbols
	return errors.Join(callsErr, testsErr, symbolsErr)
}

func inTestFile(call *graph.CallEdge) bool {
	return strings.HasSuffix(call.File, "_test.go")
}

// dropTestCalls leaves only the calls in production files in g.
func dropTestCalls(g *graph.Graph) {
	count := 0
	for index := range g.Calls {
		if !inTestFile(&g.Calls[index]) {
			count++
		}
	}
	calls := make([]graph.CallEdge, 0, count)
	for index := range g.Calls {
		if !inTestFile(&g.Calls[index]) {
			calls = append(calls, g.Calls[index])
		}
	}
	g.Calls, g.TestEdges = calls, nil
}
