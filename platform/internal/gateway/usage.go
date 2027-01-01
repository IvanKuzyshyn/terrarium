package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"

	"terrarium/internal/pricing"
)

type usageKind int

const (
	usageNone usageKind = iota
	usageClaude
	usageCodex
)

// Bounds on what the tee keeps in memory. Oversized lines or bodies are skipped, not failed. Both are
// well above maxInferenceBody, because OpenAI's final event repeats parts of the request, and skipping
// it would lose the usage.
const (
	maxSSELine  = 32 << 20
	maxJSONBody = 32 << 20
)

// usageTee passes the upstream body through unchanged and parses usage from the bytes as they go
// by. It never holds bytes back, so streaming is unaffected. It reports once, at EOF or Close.
// complete is false if the response ended without its final usage.
type usageTee struct {
	rc     io.ReadCloser
	kind   usageKind
	sse    bool
	sniff  bool // no usable Content-Type: decide SSE vs JSON from the first byte
	report func(u pricing.Usage, complete bool)

	line     []byte
	skipLine bool
	body     []byte
	skipBody bool

	usage    pricing.Usage
	complete bool

	once sync.Once
}

func newUsageTee(rc io.ReadCloser, kind usageKind, contentType string, report func(u pricing.Usage, complete bool)) io.ReadCloser {
	ct := strings.ToLower(contentType)
	t := &usageTee{rc: rc, kind: kind, report: report}
	switch {
	case strings.Contains(ct, "text/event-stream"):
		t.sse = true
	case strings.Contains(ct, "json"):
	default:
		// Sniffed so that a response without a usable header is still counted.
		t.sniff = true
	}
	return t
}

func (t *usageTee) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		t.feed(p[:n])
	}
	if err == io.EOF {
		t.finish()
	}
	return n, err
}

// Close reads what the client did not: an abandoned response is billed, but its usage is known only at
// the end.
func (t *usageTee) Close() error {
	_, _ = io.Copy(io.Discard, t)
	t.finish()
	return t.rc.Close()
}

func (t *usageTee) feed(b []byte) {
	if t.sniff {
		trimmed := bytes.TrimLeft(b, " \t\r\n")
		if len(trimmed) == 0 {
			return
		}
		t.sniff = false
		t.sse = trimmed[0] != '{'
		b = trimmed
	}
	if !t.sse {
		if t.skipBody {
			return
		}
		if len(t.body)+len(b) > maxJSONBody {
			t.skipBody, t.body = true, nil
			return
		}
		t.body = append(t.body, b...)
		return
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		chunk := b
		if i >= 0 {
			chunk = b[:i]
		}
		if !t.skipLine {
			if len(t.line)+len(chunk) > maxSSELine {
				t.skipLine, t.line = true, t.line[:0]
			} else {
				t.line = append(t.line, chunk...)
			}
		}
		if i < 0 {
			return
		}
		if !t.skipLine {
			t.sseLine(t.line)
		}
		t.line, t.skipLine = t.line[:0], false
		b = b[i+1:]
	}
}

func (t *usageTee) sseLine(line []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r"), []byte("data:"))
	if !ok {
		return
	}
	t.event(bytes.TrimSpace(data))
}

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	// CacheCreation splits CacheCreationInputTokens by lifetime.
	CacheCreation struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func (u claudeUsage) toUsage() pricing.Usage {
	long := u.CacheCreation.Ephemeral1h
	return pricing.Usage{Input: u.InputTokens, CacheWrite: max(u.CacheCreationInputTokens-long, 0), CacheWrite1h: long,
		CacheRead: u.CacheReadInputTokens, Output: u.OutputTokens}
}

type claudeEvent struct {
	Type    string       `json:"type"`
	Usage   *claudeUsage `json:"usage"`
	Message *struct {
		Usage *claudeUsage `json:"usage"`
	} `json:"message"`
}

// openAIUsage counts cached and cache-written tokens in input_tokens too.
type openAIUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens int64 `json:"output_tokens"`
}

func (u openAIUsage) toUsage() pricing.Usage {
	d := u.InputTokensDetails
	return pricing.Usage{Input: max(u.InputTokens-d.CachedTokens-d.CacheWriteTokens, 0),
		CacheWrite: d.CacheWriteTokens, CacheRead: d.CachedTokens, Output: u.OutputTokens}
}

type openAIEvent struct {
	Type     string       `json:"type"`
	Usage    *openAIUsage `json:"usage"`
	Response *struct {
		Usage *openAIUsage `json:"usage"`
	} `json:"response"`
}

// event applies one SSE data payload or a whole JSON body. Malformed data is ignored.
func (t *usageTee) event(data []byte) {
	switch t.kind {
	case usageClaude:
		var e claudeEvent
		if json.Unmarshal(data, &e) != nil {
			return
		}
		switch {
		case e.Type == "message_start" && e.Message != nil && e.Message.Usage != nil:
			t.usage = e.Message.Usage.toUsage()
		case e.Type == "message_delta" && e.Usage != nil:
			// Cumulative, so the last one wins.
			t.usage.Output = e.Usage.OutputTokens
			t.complete = true
		case !t.sse && e.Usage != nil:
			t.usage = e.Usage.toUsage()
			t.complete = true
		}
	case usageCodex:
		var e openAIEvent
		if json.Unmarshal(data, &e) != nil {
			return
		}
		switch {
		case e.Response != nil && e.Response.Usage != nil:
			// completed, incomplete and failed all carry usage, and all are billed.
			t.usage = e.Response.Usage.toUsage()
			t.complete = true
		case !t.sse && e.Usage != nil:
			t.usage = e.Usage.toUsage()
			t.complete = true
		}
	}
}

func (t *usageTee) finish() {
	t.once.Do(func() {
		if t.sse && !t.skipLine {
			t.sseLine(t.line) // the last line can lack its newline
		}
		if !t.sse && !t.skipBody && len(t.body) > 0 {
			t.event(t.body)
		}
		t.body = nil
		t.report(t.usage, t.complete)
	})
}
