package graph

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"slices"
	"strings"
	"sync"
)

// FlowRecords holds the flow functions of a graph, compressed by source file.
// They are half of a graph's text and only flow analysis reads them, so
// keeping them decoded would double the memory of every build and server.
// The zero value is empty; records of several files are joined with append.
type FlowRecords []flowBlock

type flowBlock struct {
	pkg   string // import path, the part of every ID before "::"
	file  string
	count int
	facts int
	data  []byte // compressed JSON array of FlowFunction, or nil if stored

	stored       *os.File
	offset, size int64
}

// text returns the compressed functions.
func (block flowBlock) text() ([]byte, error) {
	if block.stored == nil {
		return block.data, nil
	}
	data := make([]byte, block.size)
	if _, err := block.stored.ReadAt(data, block.offset); err != nil {
		return nil, fmt.Errorf("read flow records from the temporary file: %w", err)
	}
	return data, nil
}

// PackFlow compresses functions.
func PackFlow(functions []FlowFunction) FlowRecords {
	var records FlowRecords
	grouped := map[[2]string][]FlowFunction{}
	for _, function := range functions {
		pkg, _, _ := strings.Cut(function.ID, "::")
		key := [2]string{pkg, function.File}
		if grouped[key] == nil {
			records = append(records, flowBlock{pkg: pkg, file: function.File})
		}
		grouped[key] = append(grouped[key], function)
	}
	for index := range records {
		block := &records[index]
		held := grouped[[2]string{block.pkg, block.file}]
		block.count = len(held)
		for _, function := range held {
			block.facts += len(function.Facts)
		}
		block.data = compressed(func(w io.Writer) error {
			return jsonv2.MarshalWrite(w, held, json.DefaultOptionsV1())
		})
	}
	return records
}

// compressors holds idle compressors: each needs more than a megabyte.
var compressors = sync.Pool{New: func() any {
	compressor, err := flate.NewWriter(io.Discard, flate.BestSpeed)
	if err != nil {
		panic(err) // the level is valid
	}
	return compressor
}}

// compressed panics when write fails: it only encodes strings and integers
// into memory.
func compressed(write func(io.Writer) error) []byte {
	var data bytes.Buffer
	compressor := compressors.Get().(*flate.Writer)
	defer compressors.Put(compressor)
	compressor.Reset(&data)
	err := errors.Join(write(compressor), compressor.Close())
	if err != nil {
		panic(fmt.Sprintf("graph: compress flow records: %v", err))
	}
	return bytes.Clone(data.Bytes())
}

// Len is the number of functions.
func (records FlowRecords) Len() int {
	count := 0
	for _, block := range records {
		count += block.count
	}
	return count
}

// Facts is the number of facts of all functions.
func (records FlowRecords) Facts() int {
	count := 0
	for _, block := range records {
		count += block.facts
	}
	return count
}

// ByFile returns the records of each source file.
func (records FlowRecords) ByFile() map[string]FlowRecords {
	files := map[string]FlowRecords{}
	for _, block := range records {
		files[block.file] = append(files[block.file], block)
	}
	return files
}

// All decodes the functions one package at a time, in the order of their IDs.
// It leaves out the files that keep rejects; a nil keep selects every file.
func (records FlowRecords) All(keep func(file string) bool) iter.Seq2[FlowFunction, error] {
	return func(yield func(FlowFunction, error) bool) {
		for _, blocks := range records.packages() {
			raw, err := unpack(blocks, keep)
			if err != nil {
				yield(FlowFunction{}, err)
				return
			}
			for _, record := range raw {
				var function FlowFunction
				err := jsonv2.Unmarshal(record.value, &function, json.DefaultOptionsV1())
				if !yield(function, err) || err != nil {
					return
				}
			}
		}
	}
}

// OnDisk returns the same records with their text in a temporary file, which
// is read when they are decoded. The file has no name and is gone with the
// last record that uses it. Where that is not possible, or without space, the
// records are returned as they are.
func (records FlowRecords) OnDisk() FlowRecords {
	file, err := os.CreateTemp("", "gograph-flow-*")
	if err != nil {
		return records
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name()) // an open file cannot be removed here
		return records
	}
	moved := slices.Clone(records)
	offset := int64(0)
	for index := range moved {
		block := &moved[index]
		if block.stored != nil {
			continue
		}
		if _, err := file.Write(block.data); err != nil {
			_ = file.Close()
			return records
		}
		block.stored, block.offset, block.size = file, offset, int64(len(block.data))
		offset += block.size
		block.data = nil
	}
	if offset == 0 {
		_ = file.Close()
	}
	return moved
}

// packages groups the blocks so that the IDs of one group all come before
// those of the next.
func (records FlowRecords) packages() []FlowRecords {
	ordered := slices.Clone(records)
	slices.SortStableFunc(ordered, func(a, b flowBlock) int { return strings.Compare(a.pkg+"::", b.pkg+"::") })
	var groups []FlowRecords
	for start := 0; start < len(ordered); {
		end := start + 1
		for end < len(ordered) && ordered[end].pkg == ordered[start].pkg {
			end++
		}
		groups = append(groups, ordered[start:end])
		start = end
	}
	return groups
}

type rawFlow struct {
	id, file string
	value    jsontext.Value
}

func unpack(blocks FlowRecords, keep func(file string) bool) ([]rawFlow, error) {
	var raw []rawFlow
	for _, block := range blocks {
		if keep != nil && !keep(block.file) {
			continue
		}
		text, err := block.text()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(text)), MaxArtifactBytes+1))
		if err != nil {
			return nil, fmt.Errorf("decompress flow records: %w", err)
		}
		if int64(len(data)) > MaxArtifactBytes {
			return nil, fmt.Errorf("flow records of %s exceed %d bytes", block.file, MaxArtifactBytes)
		}
		decoder := jsontext.NewDecoder(bytes.NewBuffer(data))
		if _, err := decoder.ReadToken(); err != nil {
			return nil, err
		}
		for decoder.PeekKind() == '{' {
			start := decoder.InputOffset()
			if err := decoder.SkipValue(); err != nil {
				return nil, err
			}
			value := jsontext.Value(bytes.TrimLeft(data[start:decoder.InputOffset()], ","))
			id, _, err := flowIdentity(value)
			if err != nil {
				return nil, err
			}
			raw = append(raw, rawFlow{id: id, file: block.file, value: value})
		}
	}
	slices.SortStableFunc(raw, func(a, b rawFlow) int {
		if order := strings.Compare(a.id, b.id); order != 0 {
			return order
		}
		return strings.Compare(a.file, b.file)
	})
	return raw, nil
}

// flowIdentity reads the ID and the file of an encoded function without
// decoding its facts, which follow them.
func flowIdentity(value jsontext.Value) (id, file string, err error) {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(value))
	if _, err := decoder.ReadToken(); err != nil {
		return "", "", err
	}
	for decoder.PeekKind() == '"' {
		token, err := decoder.ReadToken()
		if err != nil {
			return "", "", err
		}
		name := token.String()
		if name != "id" && name != "file" {
			if err := decoder.SkipValue(); err != nil {
				return "", "", err
			}
			continue
		}
		if token, err = decoder.ReadToken(); err != nil {
			return "", "", err
		}
		if name == "file" {
			return id, token.String(), nil
		}
		id = token.String()
	}
	return id, "", nil
}

// MarshalJSONTo writes an array with a row for each block: package, file,
// number of functions, number of facts, and the compressed functions in
// base64.
func (records FlowRecords) MarshalJSONTo(encoder *jsontext.Encoder) error {
	if records == nil {
		return encoder.WriteToken(jsontext.Null)
	}
	if err := encoder.WriteToken(jsontext.BeginArray); err != nil {
		return err
	}
	for _, blocks := range records.packages() {
		slices.SortStableFunc(blocks, func(a, b flowBlock) int { return strings.Compare(a.file, b.file) })
		for _, block := range blocks {
			text, err := block.text()
			if err != nil {
				return err
			}
			for _, token := range []jsontext.Token{
				jsontext.BeginArray, jsontext.String(block.pkg), jsontext.String(block.file), jsontext.Int(int64(block.count)),
				jsontext.Int(int64(block.facts)), jsontext.String(base64.StdEncoding.EncodeToString(text)), jsontext.EndArray,
			} {
				if err := encoder.WriteToken(token); err != nil {
					return err
				}
			}
		}
	}
	return encoder.WriteToken(jsontext.EndArray)
}

// readFlowBlock reads a row written by MarshalJSONTo.
func readFlowBlock(decoder *jsontext.Decoder) (flowBlock, error) {
	row := &rowReader{decoder: decoder, known: []string{""}}
	if _, err := decoder.ReadToken(); err != nil {
		return flowBlock{}, err
	}
	var block flowBlock
	var data string
	row.text(&block.pkg)
	row.text(&block.file)
	row.number(&block.count)
	row.number(&block.facts)
	row.text(&data)
	if row.err != nil {
		return flowBlock{}, row.err
	}
	if token, err := decoder.ReadToken(); err != nil {
		return flowBlock{}, err
	} else if token.Kind() != ']' || block.count < 0 || block.facts < 0 || data == "" {
		return flowBlock{}, errors.New("invalid flow records in the index")
	}
	var err error
	if block.data, err = base64.StdEncoding.DecodeString(data); err != nil {
		return flowBlock{}, fmt.Errorf("invalid flow records in the index: %w", err)
	}
	return block, nil
}

// maxPendingFlowText is the uncompressed text UnmarshalJSONFrom collects
// before it compresses it.
const maxPendingFlowText = 8 << 20

// UnmarshalJSONFrom reads what MarshalJSONTo writes. It also reads the array
// of functions that earlier versions wrote, and compresses it while reading,
// holding at most one package and maxPendingFlowText at a time.
func (records *FlowRecords) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	*records = nil
	if decoder.PeekKind() == 'n' {
		return decoder.SkipValue()
	}
	if token, err := decoder.ReadToken(); err != nil {
		return err
	} else if token.Kind() != '[' {
		return fmt.Errorf("flow functions are not a JSON array")
	}
	type pending struct {
		block flowBlock
		text  bytes.Buffer
	}
	var open []*pending
	byFile := map[string]*pending{}
	size := 0
	flush := func() {
		size = 0
		for _, held := range open {
			held.text.WriteByte(']')
			held.block.data = compressed(func(w io.Writer) error { _, err := w.Write(held.text.Bytes()); return err })
			*records = append(*records, held.block)
		}
		open = open[:0]
		clear(byFile)
	}
	current := ""
	for decoder.PeekKind() != ']' {
		if decoder.PeekKind() == '[' {
			block, err := readFlowBlock(decoder)
			if err != nil {
				return err
			}
			*records = append(*records, block)
			continue
		}
		value, err := decoder.ReadValue()
		if err != nil {
			return err
		}
		id, file, err := flowIdentity(value)
		if err != nil {
			return err
		}
		pkg, _, _ := strings.Cut(id, "::")
		if pkg != current || size > maxPendingFlowText {
			flush()
			current = pkg
		}
		held := byFile[file]
		if held == nil {
			held = &pending{block: flowBlock{pkg: strings.Clone(pkg), file: strings.Clone(file)}}
			byFile[file] = held
			open = append(open, held)
			held.text.WriteByte('[')
		} else {
			held.text.WriteByte(',')
		}
		facts, err := flowFactCount(value)
		if err != nil {
			return err
		}
		held.block.count++
		held.block.facts += facts
		held.text.Write(value)
		size += len(value)
	}
	flush()
	_, err := decoder.ReadToken()
	return err
}

func flowFactCount(value jsontext.Value) (int, error) {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(value))
	if _, err := decoder.ReadToken(); err != nil {
		return 0, err
	}
	for decoder.PeekKind() == '"' {
		name, err := decoder.ReadToken()
		if err != nil {
			return 0, err
		}
		if name.String() != "facts" || decoder.PeekKind() != '[' {
			if err := decoder.SkipValue(); err != nil {
				return 0, err
			}
			continue
		}
		if _, err := decoder.ReadToken(); err != nil {
			return 0, err
		}
		count := 0
		for ; decoder.PeekKind() != ']'; count++ {
			if err := decoder.SkipValue(); err != nil {
				return 0, err
			}
		}
		return count, nil
	}
	return 0, nil
}
