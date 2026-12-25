package precise

import (
	"bytes"
	"io"
	"os"
)

// scratch keeps bytes for the time of one analysis, in memory or in a
// temporary file.
type scratch struct {
	memory bytes.Buffer
	file   *os.File
	size   int64
	remove string // the file, where an open one cannot be removed
}

// newScratch returns a scratch in memory if disk is false or no temporary
// file can be created.
func newScratch(disk bool) *scratch {
	kept := &scratch{}
	if disk {
		if file, err := os.CreateTemp("", "gograph-build-*"); err == nil {
			kept.file = file
			// Where an open file can be removed, none remains after a crash.
			if err := os.Remove(file.Name()); err != nil {
				kept.remove = file.Name()
			}
		}
	}
	return kept
}

func (kept *scratch) Write(data []byte) (int, error) {
	if kept.file == nil {
		return kept.memory.Write(data)
	}
	written, err := kept.file.Write(data)
	kept.size += int64(written)
	return written, err
}

// reader reads everything written. Several readers can be used at once.
func (kept *scratch) reader() io.Reader {
	if kept.file == nil {
		return bytes.NewReader(kept.memory.Bytes())
	}
	return io.NewSectionReader(kept.file, 0, kept.size)
}

func (kept *scratch) close() {
	if kept.file != nil {
		_ = kept.file.Close()
	}
	if kept.remove != "" {
		_ = os.Remove(kept.remove) // or the system cleans its temporary directory
	}
}
