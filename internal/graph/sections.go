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
}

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
		if err := decoder.SkipValue(); err != nil {
			return nil, err
		}
		sections[name] = Section{Offset: start, Length: decoder.InputOffset() - start}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return nil, err
	}
	return sections, nil
}

// DecodeSections decodes the members of a graph file that want selects and
// leaves the others empty. Each range must hold exactly one JSON value of its
// member's type.
func DecodeSections(r io.ReaderAt, sections map[string]Section, want func(name string) bool) (*Graph, error) {
	g := &Graph{}
	value := reflect.ValueOf(g).Elem()
	for i := range value.NumField() {
		name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("json"), ",")
		section, ok := sections[name]
		if !ok || !want(name) {
			continue
		}
		if section.Offset < 0 || section.Length <= 0 {
			return nil, fmt.Errorf("invalid range of graph section %q", name)
		}
		input := io.NewSectionReader(r, section.Offset, section.Length)
		if err := jsonv2.UnmarshalRead(input, value.Field(i).Addr().Interface(), json.DefaultOptionsV1()); err != nil {
			return nil, fmt.Errorf("decode graph section %q: %w", name, err)
		}
	}
	return g, nil
}
