package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	. "github.com/onsi/gomega"
)

var (
	specOnce   sync.Once
	specDoc    *openapi3.T
	specRouter routers.Router
	specErr    error

	// seen holds the entries of specUses that a test has used with success.
	seen sync.Map
)

func loadSpecRouter() (routers.Router, error) {
	specOnce.Do(func() {
		if specDoc, specErr = openapi3.NewLoader().LoadFromFile("openapi.yaml"); specErr != nil {
			return
		}
		// Match any host: the spec's relative server URL resolves against the test server.
		specDoc.Servers = nil
		specRouter, specErr = gorillamux.NewRouter(specDoc)
		openapi3filter.RegisterBodyDecoder("application/gzip", openapi3filter.FileBodyDecoder)
	})
	return specRouter, specErr
}

// specCovered fails if openapi.yaml has an answer, a parameter or a body field that no test uses: it could
// promise what the server does not do. specClient finds the opposite, what the spec leaves out.
func specCovered() error {
	if _, err := loadSpecRouter(); err != nil {
		return err
	}
	var missing []string
	for path, item := range specDoc.Paths.Map() {
		for method, op := range item.Operations() {
			var uses []string
			for status := range op.Responses.Map() {
				uses = append(uses, status)
			}
			for _, p := range slices.Concat(item.Parameters, op.Parameters) {
				uses = append(uses, "parameter "+p.Value.Name)
			}
			if op.RequestBody != nil {
				for field := range op.RequestBody.Value.Content.Get("application/json").Schema.Value.Properties {
					uses = append(uses, "field "+field)
				}
			}
			for _, use := range uses {
				if _, ok := seen.Load(method + " " + path + ": " + use); !ok {
					missing = append(missing, method+" "+path+": "+use)
				}
			}
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("no test uses these parts of openapi.yaml:\n  %s", strings.Join(missing, "\n  "))
	}
	return nil
}

// specClient checks the API tests' traffic against openapi.yaml: every response, and every request
// the server accepted (rejected requests are often deliberately invalid).
func specClient(t *testing.T) *http.Client {
	t.Helper()
	router, err := loadSpecRouter()
	if err != nil {
		t.Fatalf("load openapi.yaml: %v", err)
	}
	return &http.Client{Transport: specTransport{t, router}}
}

type specTransport struct {
	t      *testing.T
	router routers.Router
}

func (st specTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		reqBody, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	// Reading a stream here would wait for its end.
	stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	var respBody []byte
	if !stream {
		respBody, err = io.ReadAll(resp.Body)
		if err == nil {
			err = io.EOF
		}
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(respBody), iotest.ErrReader(err)))
	}

	check := req.Clone(context.Background())
	check.Body = io.NopCloser(bytes.NewReader(reqBody))
	route, params, err := st.router.FindRoute(check)
	if err != nil {
		st.t.Errorf("%s %s: not in openapi.yaml: %v", req.Method, req.URL.Path, err)
		return resp, nil
	}
	in := &openapi3filter.RequestValidationInput{
		Request: check, PathParams: params, Route: route,
		Options: &openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
			// Without it every status that the spec does not mention passes.
			IncludeResponseStatus: true,
			ExcludeResponseBody:   stream,
		},
	}
	use := func(what string) { seen.Store(route.Method+" "+route.Path+": "+what, true) }
	use(fmt.Sprint(resp.StatusCode))
	if resp.StatusCode < 300 {
		if err := openapi3filter.ValidateRequest(context.Background(), in); err != nil {
			st.t.Errorf("%s %s: accepted request does not match openapi.yaml: %v", req.Method, req.URL, err)
		}
		query := req.URL.Query()
		for _, p := range slices.Concat(route.PathItem.Parameters, route.Operation.Parameters) {
			name := p.Value.Name
			if p.Value.In == "path" || query.Has(name) || req.Header.Get(name) != "" {
				use("parameter " + name)
			}
			query.Del(name)
		}
		for name := range query {
			st.t.Errorf("%s %s: query parameter %s is not in openapi.yaml", req.Method, req.URL, name)
		}
		var fields map[string]any
		_ = json.Unmarshal(reqBody, &fields)
		for name := range fields {
			use("field " + name)
		}
	}
	out := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in, Status: resp.StatusCode, Header: resp.Header,
		Body: io.NopCloser(bytes.NewReader(respBody)), Options: in.Options,
	}
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		st.t.Errorf("%s %s -> %d: response does not match openapi.yaml: %v", req.Method, req.URL, resp.StatusCode, err)
	}
	return resp, nil
}

// The server takes every listed value and those at the limits that openapi.yaml gives, and none beyond them.
func TestQueryParameterLimits(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	id := e.createRun(t, alice, "r").String()
	for path, item := range specDoc.Paths.Map() {
		if item.Get == nil {
			continue
		}
		for _, p := range item.Get.Parameters {
			if p.Value.In != "query" {
				continue
			}
			answers := func(value any, want int) {
				target := fmt.Sprintf("%s?%s=%v", strings.Replace(path, "{id}", id, 1), p.Value.Name, value)
				code, _ := e.do(t, http.MethodGet, target, alice, nil)
				g.Expect(code).To(Equal(want), target)
			}
			schema := p.Value.Schema.Value
			if schema.Items != nil {
				schema = schema.Items.Value
			}
			for _, v := range schema.Enum {
				answers(v, http.StatusOK)
			}
			if schema.Min != nil {
				answers(*schema.Min, http.StatusOK)
				answers(*schema.Min-1, http.StatusBadRequest)
			}
			if schema.Max != nil {
				answers(*schema.Max, http.StatusOK)
				answers(*schema.Max+1, http.StatusBadRequest)
			}
			answers("nope", http.StatusBadRequest)
		}
	}
}
