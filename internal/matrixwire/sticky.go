// SPDX-License-Identifier: GPL-3.0-or-later

// Package matrixwire adapts Matrix JSON fields that the pinned protocol client
// does not model yet. It is deliberately limited to wire-shape translation;
// Butler's Matrix code consumes only the stable protocol fields.
package matrixwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
)

const (
	stableStickyField = "sticky"
	stableStickyTTL   = "sticky_duration_remaining_ms"
	legacyStickyField = "msc4354_sticky"
	legacyStickyTTL   = "msc4354_sticky_duration_ttl_ms"
)

// NormalizeStickyJSON maps Matrix v1.19 sticky event and sync fields to the
// field names understood by the pinned protocol client. MSC4354 was standardised after that
// release, so this adapter is required for both /sync responses and appservice
// transactions. Neither input contents nor unrelated JSON values are changed.
func NormalizeStickyJSON(body []byte) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte(`"sticky"`)) && !bytes.Contains(body, []byte(`"sticky_duration_remaining_ms"`)) {
		return body, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, false, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values in response")
		}
		return nil, false, err
	}
	changed := normalizeValue(root)
	if !changed {
		return body, false, nil
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func normalizeValue(value any) bool {
	changed := false
	switch node := value.(type) {
	case map[string]any:
		if normalizeObject(node) {
			changed = true
		}
		for key, child := range node {
			// Event content is opaque application data and must never be
			// rewritten, even if it happens to contain a "sticky" key.
			if key == "content" || key == "unsigned" {
				continue
			}
			if normalizeValue(child) {
				changed = true
			}
		}
	case []any:
		for _, child := range node {
			if normalizeValue(child) {
				changed = true
			}
		}
	}
	return changed
}

func normalizeObject(node map[string]any) bool {
	changed := false
	if unsigned, ok := node["unsigned"].(map[string]any); ok {
		if ttl, ok := unsigned[stableStickyTTL]; ok {
			unsigned[legacyStickyTTL] = ttl
			delete(unsigned, stableStickyTTL)
			changed = true
		}
	}
	sticky, ok := node[stableStickyField].(map[string]any)
	if !ok {
		return changed
	}
	if isEvent(node) {
		if _, hasDuration := sticky["duration_ms"]; hasDuration {
			node[legacyStickyField] = sticky
			delete(node, stableStickyField)
			changed = true
		}
		return changed
	}
	if events, hasEvents := sticky["events"]; hasEvents {
		if _, ok := events.([]any); ok {
			node[legacyStickyField] = sticky
			delete(node, stableStickyField)
			changed = true
		}
	}
	return changed
}

func isEvent(node map[string]any) bool {
	if _, ok := node["type"].(string); !ok {
		return false
	}
	if _, ok := node["sender"].(string); ok {
		return true
	}
	_, ok := node["event_id"].(string)
	return ok
}

// StickyTransport normalizes Matrix JSON responses before the protocol client
// decodes them. Requests and non-JSON responses pass through untouched.
type StickyTransport struct {
	Base http.RoundTripper
}

func (t *StickyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isJSON(resp.Header.Get("Content-Type")) {
		return resp, nil
	}
	body, err := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if normalized, changed, normErr := NormalizeStickyJSON(body); normErr == nil && changed {
		body = normalized
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Header.Del("Content-Encoding")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

func isJSON(contentType string) bool {
	if contentType == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == "application/json" || mediaType == "application/problem+json")
}
