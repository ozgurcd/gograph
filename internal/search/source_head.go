package search

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// sourceHeaderRange matches the "// <id> (file.go:START-END)" header that
// heads each printed declaration or region.
var sourceHeaderRange = regexp.MustCompile(`\(([^()]+\.go):(\d+)-(\d+)\)$`)

// HeadSource keeps the header and the first n lines of each block that the
// source readers print (a declaration, a region or a file outline) and says
// how many lines were left out and, for a declaration or region, which
// selector prints the rest. Blocks within the limit are unchanged.
func HeadSource(src string, n int) string {
	const separator = "\n\n---\n\n"
	blocks := strings.Split(src, separator)
	for i, block := range blocks {
		lines := strings.Split(strings.TrimRight(block, "\n"), "\n")
		if len(lines)-1 <= n {
			continue
		}
		body := lines[1:]
		kept := append([]string{lines[0]}, body[:n]...)
		note := fmt.Sprintf("// head: showing %d of %d lines", n, len(body))
		if match := sourceHeaderRange.FindStringSubmatch(lines[0]); match != nil {
			start, _ := strconv.Atoi(match[2])
			end, _ := strconv.Atoi(match[3])
			if end-start+1 == len(body) {
				note += fmt.Sprintf("; the rest is selector %s:%d-%d", match[1], start+n, end)
			}
		}
		blocks[i] = strings.Join(append(kept, note), "\n")
	}
	return strings.Join(blocks, separator)
}
