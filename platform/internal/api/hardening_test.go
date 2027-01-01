package api_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/api"
)

// The API must refuse sandbox callers even if the server is attached to their network, including on unauthenticated endpoints.
func TestRequestsFromSandboxNetworkAreRefused(t *testing.T) {
	_, sandboxNet, _ := net.ParseCIDR("172.31.250.0/24")
	h := (&api.Server{DenyNet: sandboxNet}).Handler()
	for addr, want := range map[string]int{
		"172.31.250.7:51000": http.StatusForbidden,
		"127.0.0.1:51000":    http.StatusOK,
		"garbage":            http.StatusForbidden,
	} {
		t.Run(addr, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			req.RemoteAddr = addr
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			NewWithT(t).Expect(rec.Code).To(Equal(want))
		})
	}
}
