package graph

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
)

// The largest sections of the index are lists of records that repeat the same
// names. They are stored as tables: a record is an array of its cells without
// the trailing empty ones, and a text that occurred before in the section is
// the number of its first occurrence, counted from 1. Readers also accept a
// list of objects, which earlier versions wrote.

var encodeOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.WithMarshalers(jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(func(encoder *jsontext.Encoder, calls []CallEdge) error { return writeTable(encoder, calls, callCells) }),
	jsonv2.MarshalToFunc(func(encoder *jsontext.Encoder, edges []TestEdge) error {
		return writeTable(encoder, edges, testEdgeCells)
	}),
	jsonv2.MarshalToFunc(func(encoder *jsontext.Encoder, uses []FieldUse) error {
		return writeTable(encoder, uses, fieldUseCells)
	}),
	jsonv2.MarshalToFunc(func(encoder *jsontext.Encoder, uses []VariableUse) error {
		return writeTable(encoder, uses, variableUseCells)
	}),
)))

// Legacy error reporting would buffer the entire input before decoding it.
var decodeOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false), jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(
	jsonv2.UnmarshalFromFunc(func(decoder *jsontext.Decoder, calls *[]CallEdge) error { return readTable(decoder, calls, callCells) }),
	jsonv2.UnmarshalFromFunc(func(decoder *jsontext.Decoder, edges *[]TestEdge) error {
		return readTable(decoder, edges, testEdgeCells)
	}),
	jsonv2.UnmarshalFromFunc(func(decoder *jsontext.Decoder, uses *[]FieldUse) error {
		return readTable(decoder, uses, fieldUseCells)
	}),
	jsonv2.UnmarshalFromFunc(func(decoder *jsontext.Decoder, uses *[]VariableUse) error {
		return readTable(decoder, uses, variableUseCells)
	}),
)))

type plainGraph Graph // without the methods below

// MarshalJSONTo writes the graph with tables, wherever it is encoded.
func (g Graph) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return jsonv2.MarshalEncode(encoder, (*plainGraph)(&g), encodeOptions)
}

// UnmarshalJSONFrom reads a graph with tables or with lists of objects.
func (g *Graph) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	return jsonv2.UnmarshalDecode(decoder, (*plainGraph)(g), decodeOptions)
}

// cells reads or writes the cells of one record. The functions below name the
// columns of each table once for both directions. New columns go at the end.
type cells interface {
	text(*string)
	number(*int)
	word(words []string, index *uint8)
	flags(...*bool)
}

func callCells(call *CallEdge, row cells) {
	row.text(&call.CallerSymbolID)
	row.text(&call.CallerName)
	row.text(&call.File)
	row.number(&call.Line)
	row.number(&call.Column)
	row.text(&call.CalleeRaw)
	row.text(&call.CalleeSymbolID)
	row.word(callResolutions[:], (*uint8)(&call.Resolution))
	row.flags(&call.Synthetic, &call.Precise, &call.FunctionValue)
	row.word(returnUsages[:], (*uint8)(&call.ReturnUsage))
	row.text(&call.QualifierType)
}

func testEdgeCells(edge *TestEdge, row cells) {
	row.text(&edge.TestFunc)
	row.text(&edge.File)
	row.number(&edge.Line)
	row.number(&edge.Column)
	row.text(&edge.Target)
	row.text(&edge.TargetSymbolID)
	row.word(callResolutions[:], (*uint8)(&edge.Resolution))
	row.flags(&edge.Precise)
	row.text(&edge.QualifierType)
}

func fieldUseCells(use *FieldUse, row cells) {
	row.text(&use.File)
	row.number(&use.Line)
	row.number(&use.Column)
	row.text(&use.TypeName)
	row.text(&use.Field)
	row.text(&use.Access)
	row.text(&use.Function)
	row.text(&use.Package)
}

func variableUseCells(use *VariableUse, row cells) {
	row.text(&use.File)
	row.number(&use.Line)
	row.number(&use.Column)
	row.text(&use.SymbolID)
	row.text(&use.PackageName)
	row.text(&use.Name)
	row.text(&use.Function)
}

func writeTable[T any](encoder *jsontext.Encoder, records []T, columns func(*T, cells)) error {
	if records == nil {
		return encoder.WriteToken(jsontext.Null)
	}
	if err := encoder.WriteToken(jsontext.BeginArray); err != nil {
		return err
	}
	row := &rowWriter{known: map[string]int{}}
	for index := range records {
		row.data, row.used = append(row.data[:0], '['), 1
		columns(&records[index], row)
		if err := encoder.WriteValue(append(row.data[:row.used], ']')); err != nil {
			return err
		}
	}
	return encoder.WriteToken(jsontext.EndArray)
}

type rowWriter struct {
	known map[string]int
	data  []byte
	used  int // length up to the last cell that is not empty
}

func (row *rowWriter) next() {
	if len(row.data) > 1 {
		row.data = append(row.data, ',')
	}
}

func (row *rowWriter) number(value *int) {
	row.next()
	row.data = strconv.AppendInt(row.data, int64(*value), 10)
	if *value != 0 {
		row.used = len(row.data)
	}
}

func (row *rowWriter) text(value *string) {
	number := row.known[*value]
	if number != 0 || *value == "" {
		row.number(&number)
		return
	}
	row.known[*value] = len(row.known) + 1
	row.next()
	// Invalid UTF-8 is replaced, as everywhere in the index.
	row.data, _ = jsontext.AppendQuote(row.data, *value)
	row.used = len(row.data)
}

func (row *rowWriter) word(words []string, index *uint8) {
	text := word(words, *index)
	row.text(&text)
}

func (row *rowWriter) flags(values ...*bool) {
	bits := 0
	for index, value := range values {
		if *value {
			bits |= 1 << index
		}
	}
	row.number(&bits)
}

func readTable[T any](decoder *jsontext.Decoder, records *[]T, columns func(*T, cells)) error {
	if decoder.PeekKind() == 'n' {
		*records = nil
		return decoder.SkipValue()
	}
	held := (*records)[:0]
	if held == nil {
		held = []T{}
	}
	err := visitTable(decoder, columns, func(record *T) { held = append(held, *record) })
	*records = held
	return err
}

// visitTable passes on each record of a table or a list of objects. The
// record is only valid during the call, its texts are shared by all records.
func visitTable[T any](decoder *jsontext.Decoder, columns func(*T, cells), visit func(*T)) error {
	if token, err := decoder.ReadToken(); err != nil {
		return err
	} else if token.Kind() != '[' {
		return errors.New("a section of the index is not a JSON array")
	}
	row := &rowReader{decoder: decoder, known: []string{""}, shared: map[string]string{}}
	for decoder.PeekKind() != ']' {
		var record T
		if decoder.PeekKind() != '[' {
			if err := jsonv2.UnmarshalDecode(decoder, &record, json.DefaultOptionsV1()); err != nil {
				return err
			}
			columns(&record, textSharer(row.shared))
			visit(&record)
			continue
		}
		if _, err := decoder.ReadToken(); err != nil {
			return err
		}
		columns(&record, row)
		for row.err == nil && decoder.PeekKind() != ']' { // columns of a later version
			row.err = decoder.SkipValue()
		}
		if row.err != nil {
			return row.err
		}
		if _, err := decoder.ReadToken(); err != nil {
			return err
		}
		visit(&record)
	}
	_, err := decoder.ReadToken()
	return err
}

type rowReader struct {
	decoder *jsontext.Decoder
	known   []string
	shared  map[string]string
	err     error
}

// next returns the next cell, or false if the row has no more.
func (row *rowReader) next() (jsontext.Token, bool) {
	if row.err != nil || row.decoder.PeekKind() == ']' {
		return jsontext.Token{}, false
	}
	token, err := row.decoder.ReadToken()
	row.err = err
	return token, err == nil
}

func (row *rowReader) integer(token jsontext.Token) int {
	if token.Kind() != '0' {
		row.err = fmt.Errorf("unexpected %s in a row of the index", token.Kind())
		return 0
	}
	value, err := strconv.Atoi(token.String())
	if err != nil {
		row.err = fmt.Errorf("invalid number in a row of the index: %w", err)
	}
	return value
}

func (row *rowReader) number(value *int) {
	if token, ok := row.next(); ok {
		*value = row.integer(token)
	}
}

func (row *rowReader) text(value *string) {
	token, ok := row.next()
	if !ok {
		return
	}
	if token.Kind() == '"' {
		*value = token.String()
		row.known = append(row.known, *value)
		return
	}
	number := row.integer(token)
	if number < 0 || number >= len(row.known) {
		row.err = fmt.Errorf("a row of the index refers to text %d of %d", number, len(row.known)-1)
		return
	}
	*value = row.known[number]
}

func (row *rowReader) word(words []string, index *uint8) {
	var text string
	row.text(&text)
	for number, known := range words {
		if text == known {
			*index = uint8(number)
			return
		}
	}
	if row.err == nil {
		row.err = fmt.Errorf("unknown value %q in a row of the index", text)
	}
}

func (row *rowReader) flags(values ...*bool) {
	bits := 0
	row.number(&bits)
	for index, value := range values {
		*value = bits&(1<<index) != 0
	}
}

// textSharer lets records decoded from objects share equal texts.
type textSharer map[string]string

func (shared textSharer) text(value *string) {
	known, ok := shared[*value]
	if !ok {
		known = *value
		shared[known] = known
	}
	*value = known
}

func (textSharer) number(*int)           {}
func (textSharer) word([]string, *uint8) {}
func (textSharer) flags(...*bool)        {}
