// Package snapshot archives what a run leaves in its sandbox and unpacks it in another one. An agent
// decides what is in an archive, so everyone who reads one checks it.
package snapshot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

// Dirs are the only directories in a snapshot, relative to the agent's home: the workspace and the
// transcripts of Claude Code and Codex. Everything else in the home belongs to one run: the submitted
// result, sandboxd's logs, and configuration, which the next run must not take over from an agent.
var Dirs = []string{"work", ".claude/projects", ".codex/sessions"}

const (
	// MaxBytes limits a snapshot before compression.
	MaxBytes = 1 << 30
	// MaxEntries limits files, directories and links: a million empty files are small, but slow to restore.
	MaxEntries = 250_000

	maxPath = 4096 // as in Linux
	// About what an entry costs in the archive besides its content.
	entryBytes = 1024
)

var (
	ErrTooLarge = errors.New("snapshot too large")
	ErrInvalid  = errors.New("invalid archive")
)

// Write writes Dirs as a tar archive. Processes may go on changing files meanwhile, so each file is
// consistent with its header but not necessarily with the others. Files that sandboxd cannot read, sockets,
// pipes and devices are left out.
func Write(w io.Writer, home string) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	tw := tar.NewWriter(w)
	for _, dir := range Dirs {
		if err := add(tw, root, dir); err != nil {
			return err
		}
	}
	return tw.Close()
}

// add skips what has disappeared or cannot be read, and returns only errors of the writer.
func add(tw *tar.Writer, root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil || len(name) > maxPath {
		return nil
	}
	hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
	switch {
	case info.IsDir():
		hdr.Typeflag = tar.TypeDir
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		for _, child := range children(root, name) {
			if err := add(tw, root, name+"/"+child); err != nil {
				return err
			}
		}
	case slices.Contains(Dirs, name): // replaced by a file or a link
	case info.Mode()&fs.ModeSymlink != 0:
		if hdr.Linkname, err = root.Readlink(name); err != nil {
			return nil
		}
		hdr.Typeflag = tar.TypeSymlink
		return tw.WriteHeader(hdr)
	case info.Mode().IsRegular():
		return addFile(tw, root, hdr)
	}
	return nil
}

func children(root *os.Root, dir string) []string {
	f, err := root.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	slices.Sort(names) // the same files give the same archive
	return names
}

func addFile(tw *tar.Writer, root *os.Root, hdr *tar.Header) error {
	// The file may have been replaced since Lstat. Opening through root never leaves the home, and with
	// O_NONBLOCK a pipe does not block.
	f, err := root.OpenFile(hdr.Name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	hdr.Typeflag, hdr.Size = tar.TypeReg, info.Size()
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	n, err := io.CopyN(tw, f, hdr.Size)
	if err == io.EOF { // the file became shorter
		_, err = io.CopyN(tw, zeros{}, hdr.Size-n)
	}
	return err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Pack copies the archive that a sandbox sent to w, compressed, if it holds only what Write produces and at
// most maxBytes. Secrets are overwritten wherever they appear as they are; an encoded or compressed copy stays.
func Pack(w io.Writer, archive io.Reader, secrets []string, maxBytes int64) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	in := newReader(archive, maxBytes)
	for {
		hdr, err := in.next()
		if err == io.EOF {
			return errors.Join(tw.Close(), gz.Close())
		}
		if err != nil {
			return err
		}
		hdr.Name, hdr.Linkname = redact(hdr.Name, secrets), redact(hdr.Linkname, secrets)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		content := &redactor{w: tw, secrets: secrets}
		if _, err := io.Copy(content, in.tar); err != nil {
			return err
		}
		if err := content.flush(); err != nil {
			return err
		}
	}
}

// Extract replaces Dirs in home with those of an uncompressed archive. It writes nowhere else: each
// directory is opened as a root of its own, which no path and no link in the archive leads out of.
// After an error the content is incomplete.
func Extract(home string, archive io.Reader, maxBytes int64) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	roots := map[string]*os.Root{}
	for _, dir := range Dirs {
		if err := errors.Join(root.RemoveAll(dir), root.MkdirAll(dir, 0o755)); err != nil {
			return err
		}
		if roots[dir], err = root.OpenRoot(dir); err != nil {
			return err
		}
		defer roots[dir].Close()
	}
	in := newReader(archive, maxBytes)
	for {
		hdr, err := in.next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		dir := parent(hdr.Name)
		if hdr.Name == dir {
			continue
		}
		if err := extract(roots[dir], strings.TrimPrefix(hdr.Name, dir+"/"), hdr, in.tar); err != nil {
			return err
		}
	}
}

func extract(root *os.Root, name string, hdr *tar.Header, content io.Reader) error {
	mode := fs.FileMode(hdr.Mode)
	switch hdr.Typeflag {
	case tar.TypeDir:
		return root.MkdirAll(name, mode|0o700) // its content comes next
	case tar.TypeSymlink:
		return root.Symlink(hdr.Linkname, name)
	}
	// With O_EXCL an earlier entry cannot be overwritten, nor the target of a link.
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, content)
	if err := errors.Join(err, f.Chmod(mode), f.Close()); err != nil {
		return err
	}
	return root.Chtimes(name, hdr.ModTime, hdr.ModTime)
}

// reader reads an untrusted archive.
type reader struct {
	tar            *tar.Reader
	bytes, entries int64 // left
}

func newReader(r io.Reader, maxBytes int64) *reader {
	return &reader{tar: tar.NewReader(r), bytes: maxBytes, entries: MaxEntries}
}

// next returns the next header, reduced to what Write sets. It looks at the size that the header claims,
// so a huge sparse file is refused before any of it is read.
func (r *reader) next() (*tar.Header, error) {
	h, err := r.tar.Next()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSuffix(h.Name, "/")
	if len(name) > maxPath || len(h.Linkname) > maxPath || path.Clean(name) != name || parent(name) == "" {
		return nil, fmt.Errorf("%w: path %.200q", ErrInvalid, h.Name)
	}
	out := &tar.Header{Typeflag: h.Typeflag, Name: name, Mode: h.Mode & 0o777, ModTime: h.ModTime}
	switch h.Typeflag {
	case tar.TypeDir:
	case tar.TypeReg:
		out.Size = h.Size
	case tar.TypeSymlink:
		out.Linkname = h.Linkname
	default:
		return nil, fmt.Errorf("%w: %.200q has type %q", ErrInvalid, h.Name, h.Typeflag)
	}
	if out.Typeflag != tar.TypeDir && slices.Contains(Dirs, name) {
		return nil, fmt.Errorf("%w: %q is not a directory", ErrInvalid, name)
	}
	r.entries--
	r.bytes -= entryBytes + int64(len(name)+len(out.Linkname))
	if r.entries < 0 || r.bytes < out.Size {
		return nil, ErrTooLarge
	}
	r.bytes -= out.Size
	return out, nil
}

// parent returns the one of Dirs that a clean path is in, or "".
func parent(name string) string {
	for _, dir := range Dirs {
		if name == dir || strings.HasPrefix(name, dir+"/") {
			return dir
		}
	}
	return ""
}

func redact(s string, secrets []string) string {
	for _, secret := range secrets {
		s = strings.ReplaceAll(s, secret, strings.Repeat("x", len(secret)))
	}
	return s
}

// redactor is redact for a stream. The length stays the same, because it is already in the header.
type redactor struct {
	w       io.Writer
	secrets []string
	buf     []byte
}

func (r *redactor) Write(p []byte) (int, error) {
	r.buf = append(r.buf, p...)
	longest := 1
	for _, secret := range r.secrets {
		longest = max(longest, len(secret))
		for from := 0; ; {
			i := bytes.Index(r.buf[from:], []byte(secret))
			if i < 0 {
				break
			}
			from += i
			copy(r.buf[from:], strings.Repeat("x", len(secret)))
		}
	}
	// The end may be the beginning of a secret.
	if n := len(r.buf) - (longest - 1); n > 0 {
		if _, err := r.w.Write(r.buf[:n]); err != nil {
			return 0, err
		}
		r.buf = append(r.buf[:0], r.buf[n:]...)
	}
	return len(p), nil
}

func (r *redactor) flush() error {
	_, err := r.w.Write(r.buf)
	return err
}
