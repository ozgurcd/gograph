package graph

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// Section is the byte range of one top-level member's value in a graph file.
type Section struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
	// Count is the number of elements of an array. It is missing in the
	// records of older versions.
	Count int `json:"count,omitempty"`
}

// FlowFunctionCount is the number of functions with flow records, whether or
// not DecodeSections has read them.
func (g *Graph) FlowFunctionCount() int { return max(g.FlowFunctions.Len(), g.omittedFlow) }

// ScanSections records where the value of each top-level member of a graph
// file lies, so DecodeSections can read only the members a query needs.
func ScanSections(r io.Reader) (map[string]Section, error) {
	decoder := jsontext.NewDecoder(r)
	first, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	if first.Kind() != '{' {
		return nil, errors.New("graph is not a JSON object")
	}
	sections := make(map[string]Section)
	for decoder.PeekKind() == '"' {
		token, err := decoder.ReadToken()
		if err != nil {
			return nil, err
		}
		name := token.String()
		// Both compact and indented graphs put the colon right after the name.
		start := decoder.InputOffset() + 1
		count := 0
		if decoder.PeekKind() == '[' {
			if _, err := decoder.ReadToken(); err != nil {
				return nil, err
			}
			for ; decoder.PeekKind() != ']'; count++ {
				if err := decoder.SkipValue(); err != nil {
					return nil, err
				}
			}
			if _, err := decoder.ReadToken(); err != nil {
				return nil, err
			}
		} else if err := decoder.SkipValue(); err != nil {
			return nil, err
		}
		sections[name] = Section{Offset: start, Length: decoder.InputOffset() - start, Count: count}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return nil, err
	}
	return sections, nil
}

// DecodeSections decodes the members of a graph file that want selects and
// leaves the others empty. Each range must hold exactly one JSON value of its
// member's type.
func DecodeSections(r io.ReaderAt, sections map[string]Section, want func(name string) bool, readCall func(*CallEdge)) (*Graph, error) {
	g := &Graph{}
	value := reflect.ValueOf(g).Elem()
	for i := range value.NumField() {
		name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("json"), ",")
		section, ok := sections[name]
		if !ok {
			continue
		}
		if !want(name) {
			if name == "flow_functions" {
				g.omittedFlow = section.Count
			}
			continue
		}
		if section.Offset < 0 || section.Length <= 0 {
			return nil, fmt.Errorf("invalid range of graph section %q", name)
		}
		input := io.NewSectionReader(r, section.Offset, section.Length)
		if name == "calls" && readCall != nil {
			if err := readCalls(input, readCall); err != nil {
				return nil, fmt.Errorf("decode graph section %q: %w", name, err)
			}
			continue
		}
		// An element takes at least three bytes: a wrong count must not
		// allocate more than the file justifies.
		field := value.Field(i)
		if field.Kind() == reflect.Slice && name != "flow_functions" && section.Count > 0 && int64(section.Count) <= section.Length/3 {
			field.Set(reflect.MakeSlice(field.Type(), 0, section.Count))
		}
		// Legacy error reporting would buffer the entire section.
		if err := jsonv2.UnmarshalRead(input, field.Addr().Interface(), json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false)); err != nil {
			return nil, fmt.Errorf("decode graph section %q: %w", name, err)
		}
	}
	return g, nil
}

// readCalls passes every call to visit and keeps none. Their repeated strings
// are shared: most of them occur in many calls.
func readCalls(input io.Reader, visit func(*CallEdge)) error {
	decoder := jsontext.NewDecoder(input)
	if decoder.PeekKind() == 'n' {
		return decoder.SkipValue()
	}
	if token, err := decoder.ReadToken(); err != nil {
		return err
	} else if token.Kind() != '[' {
		return errors.New("calls are not a JSON array")
	}
	shared := map[string]string{}
	share := func(text *string) {
		known, ok := shared[*text]
		if !ok {
			known = strings.Clone(*text)
			shared[known] = known
		}
		*text = known
	}
	for decoder.PeekKind() != ']' {
		var call CallEdge
		if err := jsonv2.UnmarshalDecode(decoder, &call, json.DefaultOptionsV1()); err != nil {
			return err
		}
		for _, text := range []*string{&call.CallerSymbolID, &call.CallerName, &call.CalleeRaw, &call.CalleeSymbolID, &call.QualifierType, &call.File} {
			share(text)
		}
		visit(&call)
	}
	_, err := decoder.ReadToken()
	return err
}
