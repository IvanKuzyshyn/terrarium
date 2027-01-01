package bucket

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

// The isolation tests use a real service.
func TestPutErrorsAreReadable(t *testing.T) {
	g := NewWithT(t)
	key := filepath.Join(t.TempDir(), "key")
	g.Expect(os.WriteFile(key, []byte("secret\n"), 0o600)).To(Succeed())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Amz-Checksum-Sha256") == "" || !strings.Contains(r.Header.Get("Authorization"), "Credential=terrarium/") {
			t.Errorf("unexpected request: %v", r.Header)
		}
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`<Error><Code>QuotaExceeded</Code><Message>no space left</Message></Error>`))
	}))
	b, err := Open(t.Context(), "b", "us-east-1", ts.URL, key)
	g.Expect(err).NotTo(HaveOccurred())
	put := func() error { return b.Put(t.Context(), "k", strings.NewReader("x"), make([]byte, 32)) }
	g.Expect(put()).To(MatchError("the service answered QuotaExceeded: no space left"))
	ts.Close()
	g.Expect(put()).To(MatchError(And(ContainSubstring("connection refused"), Not(ContainSubstring("http://")))))
}

// A wrong checksum must reach the caller, who can tell a damaged object from a failed transfer.
func TestGet(t *testing.T) {
	g := NewWithT(t)
	key := filepath.Join(t.TempDir(), "key")
	g.Expect(os.WriteFile(key, []byte("secret\n"), 0o600)).To(Succeed())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/b/missing" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>no such key</Message></Error>`))
			return
		}
		w.Header().Set("X-Amz-Checksum-Sha256", "kcVEgzeo13NI/NNlD4RNZqPuvMcjNqP1jW3YfJBA9AY=")
		w.Write([]byte("damaged"))
	}))
	defer ts.Close()
	b, err := Open(t.Context(), "b", "us-east-1", ts.URL, key)
	g.Expect(err).NotTo(HaveOccurred())
	_, err = b.Get(t.Context(), "missing")
	g.Expect(err).To(MatchError(fs.ErrNotExist))
	object, err := b.Get(t.Context(), "k")
	g.Expect(err).NotTo(HaveOccurred())
	defer object.Close()
	g.Expect(io.ReadAll(object)).To(Equal([]byte("damaged")))
}
