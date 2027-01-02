// Package example is the source that docs/trigger-sources.md explains. No deployment has it: only tests use it.
package example

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"terrarium/internal/trigger"
)

// Source takes JSON objects with an "id", signed with the trigger's secret.
type Source struct{}

func (Source) Authenticate(r trigger.Request, secret string) bool {
	signature, err := hex.DecodeString(r.Header.Get("X-Example-Signature"))
	return err == nil && hmac.Equal(signature, sign(r.Body, secret))
}

func (Source) Event(_ context.Context, r trigger.Request) (trigger.Event, error) {
	// From the body, which the signature covers. Whoever captures a request could change an id in a header and
	// start another run.
	var body struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return trigger.Event{}, trigger.Refusal(`the body is not a JSON object with a text "id"`)
	}
	return trigger.Event{ID: body.ID, Data: r.Body}, nil
}

func sign(body []byte, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}
