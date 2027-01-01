package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	. "github.com/onsi/gomega"
)

// The spec must be valid and, like the table in docs/contracts/api.md, describe exactly the REST routes the
// server registers.
func TestOpenAPISpecCoversRoutes(t *testing.T) {
	g := NewWithT(t)
	doc, err := openapi3.NewLoader().LoadFromData(openapiSpec)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(doc.Validate(context.Background())).To(Succeed(), "invalid spec")
	var documented []string
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			documented = append(documented, fmt.Sprintf("%s %s public=%t", method, path, op.Security != nil))
		}
	}
	var served, patterns []string
	for _, rt := range (&Server{}).restRoutes() {
		served = append(served, fmt.Sprintf("%s public=%t", rt.pattern, rt.public))
		patterns = append(patterns, rt.pattern)
	}
	g.Expect(served).To(ConsistOf(documented), "served routes must match the routes in openapi.yaml")

	contract, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "contracts", "api.md"))
	g.Expect(err).NotTo(HaveOccurred())
	var table []string
	for _, row := range regexp.MustCompile("(?m)^\\| `([A-Z]+)` \\| `(/[^`]*)`").FindAllStringSubmatch(string(contract), -1) {
		table = append(table, row[1]+" "+row[2])
	}
	g.Expect(patterns).To(ConsistOf(table), "served routes must match the table in docs/contracts/api.md")
}

// Every route that is not on this list must refuse a request without a token, and so must /mcp and
// anything unknown.
func TestOnlyTheseRoutesArePublic(t *testing.T) {
	g := NewWithT(t)
	s := &Server{}
	h := s.Handler()
	var public []string
	routes := []string{"GET /mcp", "POST /mcp", "DELETE /mcp", "GET /no-such-route"}
	for _, rt := range s.restRoutes() {
		if rt.public {
			public = append(public, rt.pattern)
		} else {
			routes = append(routes, rt.pattern)
		}
	}
	g.Expect(public).To(ConsistOf("GET /healthz", "POST /login/{provider}"))
	for _, rt := range routes {
		method, path, _ := strings.Cut(rt, " ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, strings.NewReplacer("{", "", "}", "").Replace(path), nil))
		g.Expect(rec.Code).To(Equal(http.StatusUnauthorized), rt)
	}
}

// Commands in the docs must work when pasted into zsh, the shell of macOS, which takes # for an argument.
// The run that the README starts must be one that openapi.yaml allows.
func TestDocumentedCommands(t *testing.T) {
	g := NewWithT(t)
	root := filepath.Join("..", "..", "..")
	files, err := filepath.Glob(filepath.Join(root, "docs", "contracts", "*.md"))
	g.Expect(err).NotTo(HaveOccurred())
	files = append(files, filepath.Join(root, "README.md"), filepath.Join(root, "web", "README.md"),
		filepath.Join(root, "docs", "operations.md"), filepath.Join(root, "docs", "development.md"))
	var bodies []string
	for _, file := range files {
		text, err := os.ReadFile(file)
		g.Expect(err).NotTo(HaveOccurred())
		for _, block := range regexp.MustCompile("(?s)```(?:ba)?sh\n(.*?)```").FindAllStringSubmatch(string(text), -1) {
			g.Expect(block[1]).NotTo(MatchRegexp(`(?m)(^|\s)#`), file)
			for _, body := range regexp.MustCompile(`-d '(\{[^']*\})'`).FindAllStringSubmatch(block[1], -1) {
				bodies = append(bodies, body[1])
			}
		}
	}
	doc, err := openapi3.NewLoader().LoadFromData(openapiSpec)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(bodies).To(HaveLen(1))
	var body any
	g.Expect(json.Unmarshal([]byte(bodies[0]), &body)).To(Succeed())
	g.Expect(doc.Components.Schemas["CreateRun"].Value.VisitJSON(body)).To(Succeed())
}
