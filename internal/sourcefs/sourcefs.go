// Package sourcefs provides confined access to repository source and metadata.
package sourcefs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrUnsafeSourcePath marks graph-derived paths that are not regular Go source
// files rooted directly beneath the repository. In particular, source paths
// may not contain symlink components.
var ErrUnsafeSourcePath = errors.New("unsafe repository source path")

// ErrFileTooLarge marks a regular file that exceeded a caller-supplied read
// limit. The limit is checked both before and during the read so a concurrent
// writer cannot turn a validated small file into an unbounded allocation.
var ErrFileTooLarge = errors.New("repository file exceeds read limit")

// Reader keeps repository reads and writes anchored to one directory handle.
// OpenRoot follows an explicitly supplied symlink for the repository root, but
// Root operations cannot follow descendant links outside that directory.
type Reader struct {
	root *os.Root
}

// Open creates a confined repository filesystem handle.
func Open(repositoryRoot string) (*Reader, error) {
	root, err := os.OpenRoot(repositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("open repository root: %w", err)
	}
	return &Reader{root: root}, nil
}

// Close releases the repository directory handle.
func (r *Reader) Close() error {
	if r == nil || r.root == nil {
		return nil
	}
	return r.root.Close()
}

// ReadFile reads a regular .go file without permitting absolute paths,
// traversal, descendant symlinks, special files, or a check/open identity
// swap. The rooted open is the final confinement boundary even if an entry is
// changed concurrently after the component checks.
func (r *Reader) ReadFile(name string) ([]byte, error) {
	if filepath.Ext(filepath.Clean(name)) != ".go" {
		return nil, fmt.Errorf("%w %q: source is not a .go file", ErrUnsafeSourcePath, name)
	}
	return r.ReadRegularFile(name)
}

// ReadRegularFile reads any regular repository file without permitting
// absolute paths, traversal, symlink components, special files, or a
// check/open identity swap. Callers should use ReadFile for Go source so the
// extension contract is enforced as well.
func (r *Reader) ReadRegularFile(name string) ([]byte, error) {
	return r.readRegularFile(name, 0)
}

// ReadRegularFileLimit reads a confined regular file while refusing content
// larger than maxBytes. A positive limit is required.
func (r *Reader) ReadRegularFileLimit(name string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("read repository file %q: invalid byte limit %d", name, maxBytes)
	}
	return r.readRegularFile(name, maxBytes)
}

func (r *Reader) readRegularFile(name string, maxBytes int64) ([]byte, error) {
	file, err := r.openRegularFile(name, maxBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	input := io.Reader(file)
	if maxBytes > 0 {
		input = io.LimitReader(file, maxBytes+1)
	}
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, fmt.Errorf("read repository file %q: %w", name, err)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w %q: content grew beyond %d bytes while reading", ErrFileTooLarge, name, maxBytes)
	}
	return data, nil
}

// WithRegularFile passes the opened regular file to use, for callers that read
// parts of it. The file is closed afterwards.
func (r *Reader) WithRegularFile(name string, maxBytes int64, use func(*os.File) error) error {
	file, err := r.openRegularFile(name, maxBytes)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return use(file)
}

// StreamRegularFileLimit applies the same confinement and size checks as
// ReadRegularFileLimit without buffering the whole file. consume must read to
// EOF on success and must not retain the reader.
func (r *Reader) StreamRegularFileLimit(name string, maxBytes int64, consume func(io.Reader) error) error {
	if maxBytes <= 0 {
		return fmt.Errorf("read repository file %q: invalid byte limit %d", name, maxBytes)
	}
	file, err := r.openRegularFile(name, maxBytes)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	input := &io.LimitedReader{R: file, N: maxBytes + 1}
	err = consume(input)
	if input.N == 0 {
		return fmt.Errorf("%w %q: content grew beyond %d bytes while reading", ErrFileTooLarge, name, maxBytes)
	}
	return err
}

func (r *Reader) openRegularFile(name string, maxBytes int64) (*os.File, error) {
	if r == nil || r.root == nil {
		return nil, errors.New("repository filesystem is closed")
	}
	clean := filepath.Clean(name)
	if name == "" || clean == "." || !filepath.IsLocal(clean) {
		return nil, fmt.Errorf("%w %q", ErrUnsafeSourcePath, name)
	}

	components := strings.Split(clean, string(filepath.Separator))
	prefix := ""
	var expected os.FileInfo
	for index, component := range components {
		prefix = filepath.Join(prefix, component)
		info, err := r.root.Lstat(prefix)
		if err != nil {
			return nil, fmt.Errorf("inspect repository path %q: %w", name, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w %q: symlink component %q", ErrUnsafeSourcePath, name, prefix)
		}
		if index < len(components)-1 {
			if !info.IsDir() {
				return nil, fmt.Errorf("%w %q: non-directory component %q", ErrUnsafeSourcePath, name, prefix)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w %q: repository entry is not a regular file", ErrUnsafeSourcePath, name)
		}
		expected = info
	}

	file, err := r.root.Open(clean)
	if err != nil {
		return nil, fmt.Errorf("open repository file %q: %w", name, err)
	}
	opened, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect opened repository file %q: %w", name, err)
	}
	if !opened.Mode().IsRegular() || expected == nil || !os.SameFile(expected, opened) {
		_ = file.Close()
		return nil, fmt.Errorf("%w %q: repository entry changed during open", ErrUnsafeSourcePath, name)
	}
	if maxBytes > 0 && opened.Size() > maxBytes {
		_ = file.Close()
		return nil, fmt.Errorf("%w %q: size %d bytes exceeds %d bytes", ErrFileTooLarge, name, opened.Size(), maxBytes)
	}
	return file, nil
}

// ValidateRegularFile verifies that name can be opened as the same regular,
// non-linked file observed beneath the repository root without reading its
// contents. It is intended for metadata that another trusted local tool will
// open after gograph's preflight.
func (r *Reader) ValidateRegularFile(name string) error {
	if r == nil || r.root == nil {
		return errors.New("repository filesystem is closed")
	}
	clean, expected, err := r.inspectExisting(name, false)
	if err != nil {
		return err
	}
	file, err := r.root.Open(clean)
	if err != nil {
		return fmt.Errorf("open repository file %q: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	return verifyOpenedRegular(name, file, expected)
}
