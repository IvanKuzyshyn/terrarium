// Package webhook is the source for everything that can send JSON over HTTP.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"terrarium/internal/trigger"
)

// tolerance is how far the time of a signed request may be off. Older ones are refused, so that a captured request
// is of no use later.
const tolerance = 5 * time.Minute

// Source takes requests with the secret as a bearer token or, if they have a signature, signed as in
// https://www.standardwebhooks.com. The sender chooses: either proves that it knows the secret.
type Source struct{}

func (Source) Authenticate(r trigger.Request, secret string) bool {
	if signed(r.Header) {
		return validSignature(r, secret)
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Hashed, so that the time does not depend on the length of the secret.
	got, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(secret))
	return ok && hmac.Equal(got[:], want[:])
}

func (Source) Event(_ context.Context, r trigger.Request) (trigger.Event, error) {
	id := r.Header.Get("Idempotency-Key")
	if signed(r.Header) {
		// The only one that the signature covers.
		id = r.Header.Get("Webhook-Id")
	} else if id == "" {
		sum := sha256.Sum256(r.Body)
		id = "sha256:" + hex.EncodeToString(sum[:])
	}
	return trigger.Event{ID: id, Data: r.Body}, nil
}

func signed(h http.Header) bool { return h.Get("Webhook-Signature") != "" }

func validSignature(r trigger.Request, secret string) bool {
	id, timestamp := r.Header.Get("Webhook-Id"), r.Header.Get("Webhook-Timestamp")
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || time.Since(time.Unix(seconds, 0)).Abs() > tolerance {
		return false
	}
	want, err := sign(id, timestamp, r.Body, secret)
	if err != nil {
		return false
	}
	// There are several while the sender changes its secret.
	for signature := range strings.FieldsSeq(r.Header.Get("Webhook-Signature")) {
		if hmac.Equal([]byte(signature), []byte(want)) {
			return true
		}
	}
	return false
}

func sign(id, timestamp string, body []byte, secret string) (string, error) {
	key := []byte(secret)
	if encoded, ok := strings.CutPrefix(secret, "whsec_"); ok {
		var err error
		if key, err = base64.StdEncoding.DecodeString(encoded); err != nil {
			return "", err
		}
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}
