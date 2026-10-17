package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const apiEndpoint = "https://njal.la/api/1/"
const maxJSONBytes = 8 << 20

// The endpoint is intentionally not configurable from flags or the environment.
// Tests inject an HTTP client and a loopback endpoint directly.
type apiClient struct {
	token    string
	endpoint string
	http     *http.Client
}

func newAPIClient(token string) (*apiClient, error) {
	if token == "" {
		return nil, errors.New("set NJALLA_API_TOKEN in the environment")
	}
	for _, c := range token {
		if c <= 32 || c >= 127 {
			return nil, errors.New("NJALLA_API_TOKEN must contain printable ASCII without whitespace")
		}
	}
	return &apiClient{token: token, endpoint: apiEndpoint, http: &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// No retry loop: a failed write may already have reached Njalla.
// Never include response bodies, headers, tokens, or upstream messages in errors.
func (c *apiClient) call(ctx context.Context, method string, params any, result any) error {
	payload, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", "njalla-cli-1", method, params})
	if err != nil {
		return errors.New("cannot encode API request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return errors.New("cannot create API request")
	}
	req.Header.Set("Authorization", "Njalla "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "njalla-cli/"+version)
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("request interrupted or transport failed; outcome may be unknown")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP status %d; outcome may be unknown", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
	if err != nil {
		return errors.New("cannot read API response; outcome may be unknown")
	}
	if len(body) > maxJSONBytes {
		return errors.New("API response exceeds 8 MiB; outcome may be unknown")
	}
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return errors.New("invalid API JSON; outcome may be unknown")
	}
	if envelope.JSONRPC != "" && envelope.JSONRPC != "2.0" {
		return errors.New("unexpected JSON-RPC version; outcome may be unknown")
	}
	if len(envelope.ID) != 0 && string(envelope.ID) != "null" {
		var id string
		if json.Unmarshal(envelope.ID, &id) != nil || id != "njalla-cli-1" {
			return errors.New("API response ID mismatch; outcome may be unknown")
		}
	}
	if envelope.Error != nil {
		return fmt.Errorf("Njalla API error code %d", envelope.Error.Code)
	}
	if len(envelope.Result) == 0 {
		return errors.New("API response has no result; outcome may be unknown")
	}
	if containsSecret(body, c.token) {
		return errors.New("API response contains the credential; refusing to expose or save it")
	}
	if result != nil {
		if string(envelope.Result) == "null" || json.Unmarshal(envelope.Result, result) != nil {
			return errors.New("invalid API result; outcome may be unknown")
		}
	}
	return nil
}

// Snapshot preserves every API record field, including fields unsupported by edits.
type snapshot struct {
	Version   int               `json:"version"`
	CreatedAt string            `json:"created_at"`
	Domain    string            `json:"domain"`
	Records   []json.RawMessage `json:"records"`
}

func (c *apiClient) list(ctx context.Context, domain string) (snapshot, error) {
	var result struct {
		Records *[]json.RawMessage `json:"records"`
	}
	if err := c.call(ctx, "list-records", map[string]string{"domain": domain}, &result); err != nil {
		return snapshot{}, err
	}
	if result.Records == nil {
		return snapshot{}, errors.New("list-records response has no records array")
	}
	seen := make(map[string]bool)
	for _, raw := range *result.Records {
		var r liveRecord
		if err := json.Unmarshal(raw, &r); err != nil || !validID(r.ID) || r.Type == "" || r.Name == "" {
			return snapshot{}, errors.New("invalid record in list-records response")
		}
		if seen[r.ID] {
			return snapshot{}, errors.New("duplicate record ID in list-records response")
		}
		if r.Domain != "" && normalizeDomain(r.Domain) != domain {
			return snapshot{}, errors.New("API returned a record from another domain")
		}
		seen[r.ID] = true
	}
	return snapshot{1, time.Now().UTC().Format(time.RFC3339Nano), domain, *result.Records}, nil
}

func containsSecret(data []byte, token string) bool {
	if token == "" {
		return false
	}
	if bytes.Contains(data, []byte(token)) {
		return true
	}
	var value any
	if json.Unmarshal(data, &value) != nil {
		return false
	}
	var check func(any) bool
	check = func(v any) bool {
		switch x := v.(type) {
		case string:
			return strings.Contains(x, token)
		case []any:
			for _, item := range x {
				if check(item) {
					return true
				}
			}
		case map[string]any:
			for k, item := range x {
				if strings.Contains(k, token) || check(item) {
					return true
				}
			}
		}
		return false
	}
	return check(value)
}

func filterRecords(snap snapshot, name, kind string) snapshot {
	records := make([]json.RawMessage, 0, len(snap.Records))
	for _, raw := range snap.Records {
		var r liveRecord
		if json.Unmarshal(raw, &r) == nil && recordMatches(r.record, name, kind) {
			records = append(records, raw)
		}
	}
	snap.Records = records
	return snap
}
