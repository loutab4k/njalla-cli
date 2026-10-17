package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "test-credential-never-print"

func testClient(t *testing.T, handler http.HandlerFunc) *apiClient {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	c, err := newAPIClient(testToken)
	if err != nil {
		t.Fatal(err)
	}
	c.endpoint = s.URL
	return c
}

func testReply(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": "njalla-cli-1", "result": result})
}

func TestNewAPIClientTokenAndRedirectPolicy(t *testing.T) {
	for _, token := range []string{"", "contains space", "tab\there", "line\nbreak", "nonascii-é", "control\x7f"} {
		if _, err := newAPIClient(token); err == nil {
			t.Errorf("accepted invalid token %q", token)
		}
	}
	c, err := newAPIClient(testToken)
	if err != nil {
		t.Fatal(err)
	}
	if c.endpoint != apiEndpoint || c.http.Timeout != 20*time.Second {
		t.Fatal("unexpected production endpoint or timeout")
	}
	if c.http.CheckRedirect == nil || c.http.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirects must be blocked")
	}
}

func TestAPIWireSchemaAndRawRecordPreservation(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		for key, want := range map[string]string{"Authorization": "Njalla " + testToken, "Content-Type": "application/json", "Accept": "application/json", "User-Agent": "njalla-cli/" + version} {
			if got := r.Header.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		var request map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if len(request) != 4 {
			t.Errorf("request has %d fields", len(request))
		}
		for key, want := range map[string]string{"jsonrpc": "2.0", "id": "njalla-cli-1", "method": "list-records"} {
			var value string
			if json.Unmarshal(request[key], &value) != nil || value != want {
				t.Errorf("wrong %s", key)
			}
		}
		var params map[string]string
		if json.Unmarshal(request["params"], &params) != nil || len(params) != 1 || params["domain"] != "example.com" {
			t.Error("wrong list-records params")
		}
		testReply(w, json.RawMessage(`{"records":[{"id":"42","domain":"EXAMPLE.COM.","name":"@","type":"CAA","content":"0 issue letsencrypt.org","ttl":0,"vendor_field":{"flag":true},"prio":0}]}`))
	})
	snap, err := c.list(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version != 1 || snap.Domain != "example.com" || len(snap.Records) != 1 {
		t.Fatalf("bad snapshot: %+v", snap)
	}
	if _, err := time.Parse(time.RFC3339Nano, snap.CreatedAt); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(snap.Records[0], &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["vendor_field"]; !ok {
		t.Fatal("unknown record field was lost")
	}
	if raw["type"] != "CAA" || raw["ttl"] != float64(0) {
		t.Fatal("read-only record or zero TTL was changed")
	}
}

func TestListRejectsMalformedResponses(t *testing.T) {
	cases := map[string]string{
		"invalid JSON":       `{`,
		"missing result":     `{"jsonrpc":"2.0"}`,
		"null result":        `{"result":null}`,
		"wrong version":      `{"jsonrpc":"1.0","result":{"records":[]}}`,
		"wrong ID":           `{"id":"other","result":{"records":[]}}`,
		"numeric ID":         `{"id":1,"result":{"records":[]}}`,
		"missing records":    `{"result":{}}`,
		"null records":       `{"result":{"records":null}}`,
		"wrong records type": `{"result":{"records":{}}}`,
		"nonrecord":          `{"result":{"records":[null]}}`,
		"bad ID":             `{"result":{"records":[{"id":"a b","name":"@","type":"A"}]}}`,
		"missing name":       `{"result":{"records":[{"id":"1","type":"A"}]}}`,
		"missing type":       `{"result":{"records":[{"id":"1","name":"@"}]}}`,
		"bad TTL shape":      `{"result":{"records":[{"id":"1","name":"@","type":"A","ttl":"300"}]}}`,
		"duplicate ID":       `{"result":{"records":[{"id":"1","name":"@","type":"A"},{"id":"1","name":"www","type":"A"}]}}`,
		"wrong domain":       `{"result":{"records":[{"id":"1","name":"@","type":"A","domain":"other.example"}]}}`,
		"trailing JSON":      `{"result":{"records":[]}} {}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
			if _, err := c.list(context.Background(), "example.com"); err == nil {
				t.Fatal("accepted malformed response")
			}
		})
	}
}

func TestAPIRefusesCredentialReflection(t *testing.T) {
	var escaped strings.Builder
	for _, r := range testToken {
		_, _ = fmt.Fprintf(&escaped, "\\u%04x", r)
	}
	for _, reflected := range []string{testToken, escaped.String()} {
		c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"result":{"records":[{"id":"1","name":"@","type":"TXT","content":"`+reflected+`","ttl":300}]}}`)
		})
		_, err := c.list(context.Background(), "example.com")
		if err == nil {
			t.Fatal("accepted reflected credential")
		}
		if strings.Contains(err.Error(), testToken) {
			t.Fatal("error exposed credential")
		}
	}
}

func TestAPIErrorsDoNotEchoResponseSecrets(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":401,"message":"`+testToken+`"}}`)
		})
		var result any
		err := c.call(context.Background(), "add-record", map[string]string{"domain": "example.com"}, &result)
		if err == nil || strings.Contains(err.Error(), testToken) {
			t.Fatalf("unsafe error: %v", err)
		}
	}
}

func TestAPIRejectsOversizedResponse(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", maxJSONBytes+1))
	})
	var result any
	if err := c.call(context.Background(), "list-records", nil, &result); err == nil {
		t.Fatal("accepted oversized response")
	}
}

func TestAPIRedirectsNeverForwardCredentials(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var destinationHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				destinationHits.Add(1)
				testReply(w, map[string]any{"records": []any{}})
			}))
			defer target.Close()
			var sourceHits atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				sourceHits.Add(1)
				http.Redirect(w, r, target.URL, status)
			})
			_, err := c.list(context.Background(), "example.com")
			if err == nil {
				t.Fatal("redirect unexpectedly succeeded")
			}
			if sourceHits.Load() != 1 || destinationHits.Load() != 0 {
				t.Fatal("redirect was followed or original request retried")
			}
		})
	}
}

func TestAPITransportFailuresNeverRetry(t *testing.T) {
	for _, mode := range []string{"http500", "timeout", "connection-close"} {
		t.Run(mode, func(t *testing.T) {
			var hits atomic.Int32
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				switch mode {
				case "http500":
					w.WriteHeader(http.StatusInternalServerError)
				case "timeout":
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
				case "connection-close":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				}
			})
			c.http.Timeout = 100 * time.Millisecond
			var result any
			err := c.call(context.Background(), "add-record", map[string]string{"domain": "example.com"}, &result)
			if err == nil || !strings.Contains(err.Error(), "unknown") {
				t.Fatalf("expected uncertain outcome: %v", err)
			}
			if hits.Load() != 1 {
				t.Fatalf("mutation attempted %d times", hits.Load())
			}
		})
	}
}
