package cli

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/parser"
)

func TestParseFilesKeepsTheOrderAndStops(t *testing.T) {
	failure := errors.New("failure")
	parse := func(index int) (*parser.FileResult, error) {
		if index == 3 {
			return nil, failure
		}
		return &parser.FileResult{File: graph.FileNode{Path: strconv.Itoa(index)}}, nil
	}
	next := parseFiles(t.Context(), 200, parse)
	for index := range 200 {
		result, err := next()
		if index == 3 {
			if !errors.Is(err, failure) {
				t.Fatalf("error of file 3: %v", err)
			}
			continue
		}
		if err != nil || result.File.Path != strconv.Itoa(index) {
			t.Fatalf("file %d: %+v, %v", index, result, err)
		}
	}

	// A caller that stops early must not leave the producer behind.
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(t.Context())
	next = parseFiles(ctx, 1<<20, parse)
	if _, err := next(); err != nil {
		t.Fatal(err)
	}
	cancel()
	for deadline := time.Now().Add(10 * time.Second); runtime.NumGoroutine() > before; {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines remain, %d before", runtime.NumGoroutine(), before)
		}
		time.Sleep(time.Millisecond)
	}
}
