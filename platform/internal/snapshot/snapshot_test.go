package snapshot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	. "github.com/onsi/gomega"
)

// write creates files below dir; "-> target" makes a symlink and a trailing slash a directory.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	g := NewWithT(t)
	for name, content := range files {
		p := filepath.Join(dir, name)
		g.Expect(os.MkdirAll(filepath.Dir(p), 0o755)).To(Succeed())
		if target, ok := strings.CutPrefix(content, "-> "); ok {
			g.Expect(os.Symlink(target, p)).To(Succeed())
		} else if strings.HasSuffix(name, "/") {
			g.Expect(os.MkdirAll(p, 0o755)).To(Succeed())
		} else {
			g.Expect(os.WriteFile(p, []byte(content), 0o644)).To(Succeed())
		}
	}
}

// tree is the reverse of write, without the directories.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	NewWithT(t).Expect(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[name] = "-> " + target
			return err
		case d.Type().IsRegular():
			data, err := os.ReadFile(p)
			out[name] = string(data)
			return err
		}
		return nil
	})).To(Succeed())
	return out
}

// pack returns what is stored for home, uncompressed.
func pack(t *testing.T, home string, secrets ...string) []byte {
	t.Helper()
	g := NewWithT(t)
	var archive, packed bytes.Buffer
	g.Expect(Write(&archive, home)).To(Succeed())
	// One byte at a time, so that every secret is split between writes.
	g.Expect(Pack(&packed, iotest.OneByteReader(&archive), secrets, MaxBytes)).To(Succeed())
	gz, err := gzip.NewReader(&packed)
	g.Expect(err).NotTo(HaveOccurred())
	data, err := io.ReadAll(gz)
	g.Expect(err).NotTo(HaveOccurred())
	return data
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	from, to := t.TempDir(), t.TempDir()
	deep := "work/" + strings.Repeat("d/", 200) // too long for a plain tar header
	kept := map[string]string{
		"work/src/main.go":               "package main",
		"work/.git/config":               "[core]",
		"work/empty":                     "",
		"work/ünï":                       "text",
		"work/bin/tool":                  "-> ../src/main.go",
		"work/python":                    "-> /usr/bin/python3",
		"work/dangling":                  "-> nowhere",
		"work/result":                    "-> ../.terrarium/result.json", // the link, not what it points to
		".claude/projects/-home/s.jsonl": "{}",
		".codex/sessions/2027/r.jsonl":   "{}",
	}
	write(t, from, kept)
	write(t, from, map[string]string{
		deep: "", ".terrarium/result.json": "old result", ".sandboxd/agent.out": "log", ".codex/config.toml": "key",
		".bashrc": "evil", ".claude/settings.json": "{}",
	})
	g.Expect(syscall.Mkfifo(filepath.Join(from, "work/pipe"), 0o644)).To(Succeed())
	main := filepath.Join("work", "src", "main.go")
	g.Expect(os.Chmod(filepath.Join(from, main), 0o755|fs.ModeSetuid)).To(Succeed())
	old := time.Unix(1_700_000_000, 0)
	g.Expect(os.Chtimes(filepath.Join(from, main), old, old)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(from, "work/unreadable"), nil, 0)).To(Succeed())

	archive := pack(t, from)
	write(t, to, map[string]string{"work/left over": "x", ".terrarium/new": "stays"})
	kept[".terrarium/new"] = "stays"
	for range 2 { // a repeated restore gives the same
		g.Expect(Extract(to, bytes.NewReader(archive), MaxBytes)).To(Succeed())
		g.Expect(tree(t, to)).To(Equal(kept))
	}
	info, err := os.Stat(filepath.Join(to, main))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(info.Mode()).To(Equal(fs.FileMode(0o755)), "setuid is dropped")
	g.Expect(info.ModTime()).To(BeTemporally("==", old))
	g.Expect(filepath.Join(to, deep)).To(BeADirectory())
}

func TestWriteDoesNotFollowADirectoryThatIsALink(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	home := t.TempDir()
	write(t, home, map[string]string{".terrarium/result.json": "old result", ".codex/sessions": "-> ../.terrarium"})
	var archive bytes.Buffer
	g.Expect(Write(&archive, home)).To(Succeed())
	g.Expect(archive.String()).NotTo(ContainSubstring("result"))
}

// An agent's background processes can outlive it.
func TestWriteWhileFilesChange(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	home := t.TempDir()
	write(t, home, map[string]string{"work/a": "", "work/b": "b"})
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		p := filepath.Join(home, "work/a")
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			switch i % 4 {
			case 0:
				os.Remove(p)
				os.WriteFile(p, bytes.Repeat([]byte("a"), 1<<20), 0o644)
			case 1:
				os.Truncate(p, 10)
			case 2:
				os.Remove(p)
				os.Symlink("b", p)
			case 3:
				os.Remove(p)
				syscall.Mkfifo(p, 0o644)
			}
		}
	}()
	for range 200 {
		var archive bytes.Buffer
		g.Expect(Write(&archive, home)).To(Succeed())
		g.Expect(Pack(io.Discard, &archive, nil, MaxBytes)).To(Succeed())
	}
	close(stop)
	<-stopped
}

func TestPackOverwritesSecrets(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	const secret, other, marker = "s3cr3t-s3cr3t", "another-secret", "planted-marker"
	home := t.TempDir()
	write(t, home, map[string]string{
		"work/.git/config":           "url = http://terrarium:" + secret + "@gateway/github\n",
		"work/twice":                 secret + secret + " " + other,
		"work/almost":                secret[:len(secret)-1],
		"work/" + secret + "/a":      marker,
		"work/link":                  "-> /tmp/" + secret,
		".claude/projects/p/s.jsonl": strings.Repeat("x", 100_000) + secret + marker,
	})
	var raw bytes.Buffer
	g.Expect(Write(&raw, home)).To(Succeed())
	for _, s := range []string{secret, other, marker} {
		g.Expect(raw.String()).To(ContainSubstring(s), "control: the search finds it before")
	}
	packed := pack(t, home, secret, other)
	g.Expect(bytes.Contains(packed, []byte(secret))).To(BeFalse())
	g.Expect(bytes.Contains(packed, []byte(other))).To(BeFalse())
	g.Expect(bytes.Count(packed, []byte(marker))).To(Equal(2), "everything else stays")
	to := t.TempDir()
	g.Expect(Extract(to, bytes.NewReader(packed), MaxBytes)).To(Succeed())
	g.Expect(tree(t, to)).To(And(HaveKeyWithValue("work/almost", secret[:len(secret)-1]),
		HaveKeyWithValue("work/twice", strings.Repeat("x", 2*len(secret))+" "+strings.Repeat("x", len(other)))))
}

// What Write never produces. OUTSIDE stands for a directory next to the home.
func TestHostileArchives(t *testing.T) {
	t.Parallel()
	file := func(name, content string) entry {
		return entry{tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(content)), Mode: 0o644}, content}
	}
	typed := func(typ byte, name, link string) entry {
		return entry{tar.Header{Typeflag: typ, Name: name, Linkname: link, Mode: 0o777}, ""}
	}
	many := make([]entry, MaxEntries+1)
	for i := range many {
		many[i] = typed(tar.TypeDir, "work/d", "")
	}
	const limit = 2 * MaxEntries * entryBytes
	for name, c := range map[string]struct {
		entries []entry
		want    error // nil: looks harmless, and only the file system refuses it
	}{
		"parent":                   {[]entry{file("../evil", "x")}, ErrInvalid},
		"parent inside":            {[]entry{file("work/../../evil", "x")}, ErrInvalid},
		"back to the home":         {[]entry{file("work/../.bashrc", "x")}, ErrInvalid},
		"absolute":                 {[]entry{file("/work/evil", "x")}, ErrInvalid},
		"dot":                      {[]entry{file("./work/evil", "x")}, ErrInvalid},
		"old result":               {[]entry{file(".terrarium/result.json", "{}")}, ErrInvalid},
		"settings":                 {[]entry{file(".claude/settings.json", "{}")}, ErrInvalid},
		"similar name":             {[]entry{file("workshop/a", "x")}, ErrInvalid},
		"workspace is a link":      {[]entry{typed(tar.TypeSymlink, "work", "OUTSIDE")}, ErrInvalid},
		"hardlink":                 {[]entry{typed(tar.TypeLink, "work/a", "/etc/passwd")}, ErrInvalid},
		"character device":         {[]entry{typed(tar.TypeChar, "work/a", "")}, ErrInvalid},
		"block device":             {[]entry{typed(tar.TypeBlock, "work/a", "")}, ErrInvalid},
		"pipe":                     {[]entry{typed(tar.TypeFifo, "work/a", "")}, ErrInvalid},
		"long path":                {[]entry{file("work/"+strings.Repeat("a/", maxPath)+"a", "x")}, ErrInvalid},
		"huge file, never sent":    {[]entry{{tar.Header{Typeflag: tar.TypeReg, Name: "work/a", Size: 10 << 40}, ""}}, ErrTooLarge},
		"many entries":             {many, ErrTooLarge},
		"cut off inside a file":    {[]entry{{tar.Header{Typeflag: tar.TypeReg, Name: "work/a", Size: 1000, Mode: 0o644}, "short"}}, io.ErrUnexpectedEOF},
		"through a link":           {[]entry{typed(tar.TypeSymlink, "work/l", "../.."), file("work/l/evil", "x")}, nil},
		"through an absolute link": {[]entry{typed(tar.TypeSymlink, "work/l", "OUTSIDE"), file("work/l/evil", "x")}, nil},
		"onto a link":              {[]entry{typed(tar.TypeSymlink, "work/l", "OUTSIDE/evil"), file("work/l", "x")}, nil},
		"directory through a link": {[]entry{typed(tar.TypeSymlink, "work/l", "OUTSIDE"), typed(tar.TypeDir, "work/l/evil", "")}, nil},
		"link through a link":      {[]entry{typed(tar.TypeSymlink, "work/l", "OUTSIDE"), typed(tar.TypeSymlink, "work/l/evil", "x")}, nil},
		"twice":                    {[]entry{file("work/a", "1"), file("work/a", "2")}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			top := t.TempDir()
			outside, home := filepath.Join(top, "outside"), filepath.Join(top, "home")
			write(t, top, map[string]string{"outside/": "", "home/.bashrc": "original"})
			archive := build(t, outside, c.entries)

			err := Extract(home, bytes.NewReader(archive), limit)
			if c.want == nil {
				g.Expect(err).To(HaveOccurred())
			} else {
				g.Expect(err).To(MatchError(c.want))
				g.Expect(Pack(io.Discard, bytes.NewReader(archive), nil, limit)).To(MatchError(c.want))
			}
			got := tree(t, top)
			g.Expect(got).To(HaveKeyWithValue("home/.bashrc", "original"))
			delete(got, "home/.bashrc")
			for p := range got {
				g.Expect(p).To(HavePrefix("home/work/"), "written outside the workspace")
			}
			g.Expect(os.ReadDir(outside)).To(BeEmpty())
			g.Expect(filepath.Join(top, "evil")).NotTo(BeAnExistingFile())
		})
	}
}

func TestSizeLimitCountsAllFiles(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	home := t.TempDir()
	write(t, home, map[string]string{"work/a": strings.Repeat("a", 6000), "work/b": strings.Repeat("b", 6000)})
	var archive bytes.Buffer
	g.Expect(Write(&archive, home)).To(Succeed())
	for limit, want := range map[int64]error{15_000: ErrTooLarge, 20_000: nil} {
		err := Pack(io.Discard, bytes.NewReader(archive.Bytes()), nil, limit)
		if want == nil {
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(Extract(t.TempDir(), bytes.NewReader(archive.Bytes()), limit)).To(Succeed())
		} else {
			g.Expect(err).To(MatchError(want))
			g.Expect(Extract(t.TempDir(), bytes.NewReader(archive.Bytes()), limit)).To(MatchError(want))
		}
	}
}

// A sparse file costs nothing in the sandbox, and takes its full size in an archive.
func TestSparseFile(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	home := t.TempDir()
	write(t, home, map[string]string{"work/sparse": ""})
	g.Expect(os.Truncate(filepath.Join(home, "work/sparse"), 1<<40)).To(Succeed())
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Write(w, home) }()
	g.Expect(Pack(io.Discard, r, nil, MaxBytes)).To(MatchError(ErrTooLarge))
	r.Close() // what closing the response does to sandboxd
	g.Eventually(done, "5s").Should(Receive(HaveOccurred()))
}

type entry struct {
	tar.Header
	content string
}

func build(t *testing.T, outside string, entries []entry) []byte {
	t.Helper()
	g := NewWithT(t)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.Header
		h.Linkname = strings.ReplaceAll(h.Linkname, "OUTSIDE", outside)
		g.Expect(tw.WriteHeader(&h)).To(Succeed())
		_, err := tw.Write([]byte(e.content))
		g.Expect(err).NotTo(HaveOccurred())
	}
	tw.Close() // fails if the last file is meant to be incomplete
	return buf.Bytes()
}
