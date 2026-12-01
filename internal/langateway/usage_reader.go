package langateway

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
)

const maxUsageLine = 256 << 10

type responseUsageParser struct {
	sse      bool
	line     []byte
	jsonTail []byte
	usage    *Usage
}

func newResponseUsageParser(contentType string) *responseUsageParser {
	return &responseUsageParser{sse: strings.Contains(strings.ToLower(contentType), "text/event-stream")}
}

func (p *responseUsageParser) feed(b []byte) {
	if p.sse {
		p.feedSSE(b)
		return
	}
	// Keep only a small tail while looking for the response's usage object.
	// This never accumulates the response body.
	p.jsonTail = append(p.jsonTail, b...)
	p.findJSONUsage()
	if len(p.jsonTail) > maxUsageLine {
		p.jsonTail = append([]byte(nil), p.jsonTail[len(p.jsonTail)-maxUsageLine:]...)
	}
}

func (p *responseUsageParser) feedSSE(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if len(p.line)+len(b) <= maxUsageLine {
				p.line = append(p.line, b...)
			}
			return
		}
		p.line = append(p.line, b[:i]...)
		p.parseSSELine(p.line)
		p.line = p.line[:0]
		b = b[i+1:]
	}
}

func (p *responseUsageParser) finish() *Usage {
	if p.sse && len(p.line) > 0 {
		p.parseSSELine(p.line)
		p.line = nil
	}
	return p.usage
}

func (p *responseUsageParser) parseSSELine(line []byte) {
	line = bytes.TrimSuffix(line, []byte{'\r'})
	line = bytes.TrimSpace(line)
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	value := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
	if usage, ok := parseUsageJSON(value); ok {
		p.usage = usage
	}
}

func (p *responseUsageParser) findJSONUsage() {
	for start := 0; ; {
		i := bytes.Index(p.jsonTail[start:], []byte(`"usage"`))
		if i < 0 {
			return
		}
		i += start + len(`"usage"`)
		for i < len(p.jsonTail) && (p.jsonTail[i] == ' ' || p.jsonTail[i] == '\t' || p.jsonTail[i] == '\r' || p.jsonTail[i] == '\n' || p.jsonTail[i] == ':') {
			i++
		}
		if i >= len(p.jsonTail) || p.jsonTail[i] != '{' {
			start = i
			continue
		}
		end, complete := jsonObjectEnd(p.jsonTail[i:])
		if !complete {
			return
		}
		if usage, ok := parseUsageObject(p.jsonTail[i : i+end]); ok {
			p.usage = usage
		}
		start = i + end
	}
}

func jsonObjectEnd(b []byte) (int, bool) {
	depth := 0
	inString := false
	escaped := false
	for i, c := range b {
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func parseUsageJSON(b []byte) (*Usage, bool) {
	if bytes.Equal(bytes.TrimSpace(b), []byte("[DONE]")) {
		return nil, false
	}
	var envelope struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil || len(envelope.Usage) == 0 || bytes.Equal(envelope.Usage, []byte("null")) {
		return nil, false
	}
	return parseUsageObject(envelope.Usage)
}

func parseUsageObject(b []byte) (*Usage, bool) {
	var value struct {
		PromptTokens    *int64 `json:"prompt_tokens"`
		GeneratedTokens *int64 `json:"completion_tokens"`
	}
	if err := json.Unmarshal(b, &value); err != nil {
		return nil, false
	}
	return &Usage{PromptTokens: value.PromptTokens, GeneratedTokens: value.GeneratedTokens}, true
}

type usageReader struct {
	io.ReadCloser
	parser *responseUsageParser
	finish func(*Usage)
	once   sync.Once
}

func (r *usageReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.parser.feed(p[:n])
	}
	if err != nil {
		r.complete()
	}
	return n, err
}

func (r *usageReader) Close() error {
	r.complete()
	return r.ReadCloser.Close()
}

func (r *usageReader) complete() {
	r.once.Do(func() { r.finish(r.parser.finish()) })
}
