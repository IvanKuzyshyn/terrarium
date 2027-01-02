package webhook

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"terrarium/internal/trigger"
)

const (
	secret = "a secret that only the sender knows"
	plain  = "not a real secret, only a test"
	body   = `{"test": 2432232314}`
)

// Made here, because secret scanners report a literal of this form.
var encoded = "whsec_" + base64.StdEncoding.EncodeToString([]byte(plain))

func request(headers ...string) trigger.Request {
	h := http.Header{}
	for i := 0; i < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return trigger.Request{Header: h, Body: []byte(body)}
}

func TestSignatureIsThatOfStandardWebhooks(t *testing.T) {
	g := NewWithT(t)
	// printf '%s' "e1.1614265330.$body" | openssl dgst -sha256 -hmac "$plain" -binary | base64
	const want = "v1,a01edfJAWXpQM0zPDb7dS1cAXHaHxiQpPpAFoX3Kr+A="
	g.Expect(sign("e1", "1614265330", []byte(body), encoded)).To(Equal(want))
	g.Expect(sign("e1", "1614265330", []byte(body), plain)).To(Equal(want), "a secret that is not encoded")
}

func TestAuthenticate(t *testing.T) {
	now := strconv.FormatInt(time.Now().Unix(), 10)
	ago := func(d time.Duration) string { return strconv.FormatInt(time.Now().Add(-d).Unix(), 10) }
	signed := func(id, timestamp, secret string) trigger.Request {
		signature, _ := sign(id, timestamp, []byte(body), secret)
		return request("webhook-id", id, "webhook-timestamp", timestamp, "webhook-signature", signature)
	}
	with := func(r trigger.Request, header, value string) trigger.Request {
		r.Header.Set(header, value)
		return r
	}
	other := signed("e1", now, secret)
	other.Body = []byte(`{}`)
	valid := signed("e1", now, secret).Header.Get("Webhook-Signature")
	for name, c := range map[string]struct {
		request trigger.Request
		secret  string
		ok      bool
	}{
		"token":                    {request("Authorization", "Bearer "+secret), secret, true},
		"token with prefix":        {request("Authorization", "Bearer "+encoded), encoded, true},
		"no credentials":           {request(), secret, false},
		"wrong token":              {request("Authorization", "Bearer "+secret+"x"), secret, false},
		"part of the token":        {request("Authorization", "Bearer "+secret[:10]), secret, false},
		"empty token":              {request("Authorization", "Bearer "), secret, false},
		"other scheme":             {request("Authorization", "Basic "+secret), secret, false},
		"no scheme":                {request("Authorization", secret), secret, false},
		"signature":                {signed("e1", now, secret), secret, true},
		"signature, base64 secret": {signed("e1", now, encoded), encoded, true},
		"signature of two secrets": {with(signed("e1", now, secret), "webhook-signature", "v1,b2xk "+valid), secret, true},
		"four minutes old":         {signed("e1", ago(4*time.Minute), secret), secret, true},
		"replayed later":           {signed("e1", ago(6*time.Minute), secret), secret, false},
		"from the future":          {signed("e1", ago(-6*time.Minute), secret), secret, false},
		"wrong secret":             {signed("e1", now, secret+"x"), secret, false},
		"changed body":             {other, secret, false},
		"changed id":               {with(signed("e1", now, secret), "webhook-id", "e2"), secret, false},
		"changed time":             {with(signed("e1", ago(time.Hour), secret), "webhook-timestamp", now), secret, false},
		"no time":                  {with(signed("e1", now, secret), "webhook-timestamp", ""), secret, false},
		"broken secret":            {signed("e1", now, "whsec_?"), "whsec_?", false},
		"other version":            {with(signed("e1", now, secret), "webhook-signature", "v1a,"+strings.TrimPrefix(valid, "v1,")), secret, false},
		// Whoever can capture a request must not get around the signature with a header.
		"wrong signature, right token": {with(with(signed("e1", now, secret), "webhook-signature", "v1,x"), "Authorization", "Bearer "+secret), secret, false},
	} {
		t.Run(name, func(t *testing.T) {
			NewWithT(t).Expect(Source{}.Authenticate(c.request, c.secret)).To(Equal(c.ok))
		})
	}
}

func TestEventID(t *testing.T) {
	g := NewWithT(t)
	id := func(r trigger.Request) string {
		e, err := Source{}.Event(t.Context(), r)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(string(e.Data)).To(Equal(string(r.Body)))
		return e.ID
	}
	g.Expect(id(request("Idempotency-Key", "e1"))).To(Equal("e1"))
	g.Expect(id(request("webhook-signature", "v1,x", "webhook-id", "e1", "Idempotency-Key", "not signed"))).To(Equal("e1"))
	g.Expect(id(request("webhook-signature", "v1,x", "Idempotency-Key", "not signed"))).To(BeEmpty())
	// Without an id the body decides: the same one is the same event, and any other is another.
	first := id(request())
	g.Expect(first).To(MatchRegexp("^sha256:[0-9a-f]{64}$"))
	g.Expect(id(request("webhook-id", "not signed"))).To(Equal(first))
	changed := request()
	changed.Body = append(changed.Body, ' ')
	g.Expect(id(changed)).NotTo(Equal(first))
}
