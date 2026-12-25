package graph

import (
	"encoding/json/jsontext"
	"fmt"
)

// A large repository has a million calls, each with a resolution and a return
// usage. One byte for each instead of a string keeps a call a quarter smaller.
// The index spells them out.

// CallResolution records how precise analysis established a call's target.
// The zero value means that nothing is known.
type CallResolution uint8

// The values are in the order of their spellings: the graph is sorted by them.
const (
	CallResolutionCHA CallResolution = iota + 1
	// CallResolutionFuncValue marks a call the type checker proves is a call
	// through a function value (a func-typed field, variable or parameter),
	// not a call of a declared function or method, or an interface call that
	// no repository type can receive. It never matches a declaration by name; the function values stored there are recorded as
	// references where they are assigned.
	CallResolutionFuncValue
	CallResolutionStatic
	CallResolutionSynthetic
)

var callResolutions = [...]string{"", "cha_possible_target", "func_value", "resolved_static", "synthetic_wrapper"}

func (resolution CallResolution) String() string { return word(callResolutions[:], uint8(resolution)) }

// MarshalJSONTo writes the resolution as a string.
func (resolution CallResolution) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return encoder.WriteToken(jsontext.String(resolution.String()))
}

// UnmarshalJSONFrom reads a resolution written by MarshalJSONTo.
func (resolution *CallResolution) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	return readWord(decoder, callResolutions[:], (*uint8)(resolution))
}

// ReturnUsage describes how the caller consumes the result of a call. The
// zero value means that the call is an argument or part of an expression.
type ReturnUsage uint8

// The values are in the order of their spellings: the graph is sorted by them.
const (
	ReturnAssigned ReturnUsage = iota + 1
	ReturnDeferred
	ReturnDiscarded
	ReturnGoroutine
	ReturnPartiallyIgnored
	ReturnReturned
)

var returnUsages = [...]string{"", "assigned", "deferred", "discarded", "goroutine", "partially_ignored", "returned"}

func (usage ReturnUsage) String() string { return word(returnUsages[:], uint8(usage)) }

// MarshalJSONTo writes the usage as a string.
func (usage ReturnUsage) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return encoder.WriteToken(jsontext.String(usage.String()))
}

// UnmarshalJSONFrom reads a usage written by MarshalJSONTo.
func (usage *ReturnUsage) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	return readWord(decoder, returnUsages[:], (*uint8)(usage))
}

func word(words []string, index uint8) string {
	if int(index) < len(words) {
		return words[index]
	}
	return fmt.Sprintf("unknown(%d)", index)
}

func readWord(decoder *jsontext.Decoder, words []string, target *uint8) error {
	value, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	if value.Kind() == '"' {
		text := value[1 : len(value)-1]
		for index, known := range words {
			if string(text) == known {
				*target = uint8(index)
				return nil
			}
		}
	}
	return fmt.Errorf("unknown value %s in a call of the index", value)
}
