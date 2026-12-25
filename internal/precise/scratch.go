package precise

import (
	"bytes"
	"errors"
	"io"
	"os"
)

// scratch keeps bytes for the time of one analysis, in memory or in a
// temporary file.
type scratch struct {
	memory bytes.Buffer
	file   *os.File
	size   int64
}

// newScratch returns a scratch in memory if disk is false or no temporary
// file can be created.
func newScratch(disk bool) *scratch {
	kept := &scratch{}
	if disk {
		if file, err := os.CreateTemp("", "gograph-build-*"); err == nil {
			kept.file = file
			// Where an open file can be removed, none remains after a crash.
			_ = os.Remove(file.Name())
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
		if err := os.Remove(kept.file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return // the system cleans its temporary directory
		}
	}
}
