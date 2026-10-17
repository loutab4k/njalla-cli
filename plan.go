package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"reflect"
	"sort"
	"strings"
)

// Pointer fields make explicit zero distinguishable from an omitted field.
type record struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     *int   `json:"ttl"`
	Prio    *int   `json:"prio,omitempty"`
}

type liveRecord struct {
	ID     string `json:"id"`
	Domain string `json:"domain,omitempty"`
	record
}

type operation struct {
	Action string  `json:"action"`
	Domain string  `json:"domain"`
	ID     string  `json:"id,omitempty"`
	Expect *record `json:"expect,omitempty"`
	Record *record `json:"record,omitempty"`
}

type plan struct {
	Version    int         `json:"version"`
	Operations []operation `json:"operations"`
}

func readPlan(path string) (plan, error) {
	f, err := os.Open(path)
	if err != nil {
		return plan{}, errors.New("cannot open plan file")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxJSONBytes+1))
	if err != nil || len(b) > maxJSONBytes {
		return plan{}, errors.New("cannot read plan, or plan exceeds 8 MiB")
	}
	// Reject duplicate keys too: encoding/json would silently keep the last.
	if err := uniqueJSONKeys(b); err != nil {
		return plan{}, err
	}
	var p plan
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil {
		return p, errors.New("invalid plan JSON or unknown field")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return p, errors.New("plan must contain exactly one JSON object")
	}
	return p, p.validate()
}

func uniqueJSONKeys(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	var value func() error
	value = func() error {
		t, err := d.Token()
		if err != nil {
			return errors.New("invalid plan JSON")
		}
		if delim, ok := t.(json.Delim); ok {
			switch delim {
			case '{':
				keys := map[string]bool{}
				for d.More() {
					key, err := d.Token()
					if err != nil {
						return errors.New("invalid plan JSON")
					}
					s, ok := key.(string)
					if !ok || keys[s] {
						return errors.New("duplicate JSON key in plan")
					}
					for _, ch := range s {
						if !(ch >= 'a' && ch <= 'z' || ch == '_') {
							return errors.New("plan keys must use exact lowercase ASCII spelling")
						}
					}
					keys[s] = true
					if err := value(); err != nil {
						return err
					}
				}
			case '[':
				for d.More() {
					if err := value(); err != nil {
						return err
					}
				}
			default:
				return errors.New("invalid plan JSON")
			}
			if _, err := d.Token(); err != nil {
				return errors.New("invalid plan JSON")
			}
		}
		return nil
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("plan must contain exactly one JSON object")
	}
	return nil
}

func normalizeDomain(s string) string { return strings.ToLower(strings.TrimSuffix(s, ".")) }

func validHost(s string, underscore bool) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || underscore && c == '_') {
				return false
			}
		}
	}
	return true
}

func validID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if c <= 32 || c >= 127 {
			return false
		}
	}
	return true
}

func validateRecord(r *record, domain string) error {
	if r == nil {
		return errors.New("record is required")
	}
	switch r.Type {
	case "A", "AAAA", "CNAME", "TXT", "MX", "NS":
	default:
		return errors.New("supported write types: A, AAAA, CNAME, TXT, MX, NS")
	}
	name := r.Name
	if name != "@" {
		if strings.HasPrefix(name, "*.") {
			name = strings.TrimPrefix(name, "*.")
		} else if name == "*" {
			name = "wildcard"
		}
		underscore := r.Type == "TXT" || r.Type == "CNAME"
		if !validHost(name, underscore) || strings.EqualFold(name, domain) || strings.HasSuffix(strings.ToLower(name), "."+domain) {
			return errors.New("name must be relative ASCII, '*' or '@'; use punycode for IDNs")
		}
		if len(r.Name)+1+len(domain) > 253 {
			return errors.New("record name is too long")
		}
	}
	if r.TTL == nil || *r.TTL < 0 || int64(*r.TTL) > 2147483647 {
		return errors.New("ttl is required and must be 0..2147483647 seconds")
	}
	if len(r.Content) == 0 || len(r.Content) > 65535 {
		return errors.New("content must contain 1..65535 bytes")
	}
	for _, c := range r.Content {
		if c < 32 || c == 127 {
			return errors.New("content must not contain control characters")
		}
	}
	switch r.Type {
	case "A":
		ip, err := netip.ParseAddr(r.Content)
		if err != nil || !ip.Is4() {
			return errors.New("A content must be IPv4")
		}
	case "AAAA":
		ip, err := netip.ParseAddr(r.Content)
		if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
			return errors.New("AAAA content must be unscoped IPv6")
		}
	case "CNAME", "MX", "NS":
		if !validHost(strings.TrimSuffix(r.Content, "."), false) {
			return errors.New("content must be an ASCII hostname")
		}
	case "TXT":
		if strings.Contains(r.Content, "\"") {
			return errors.New("Njalla TXT content must not contain double quotes")
		}
	}
	if r.Type == "MX" {
		if r.Prio == nil || *r.Prio < 1 || *r.Prio > 65535 {
			return errors.New("MX prio is required and must be 1..65535 (Njalla rejects 0)")
		}
	} else if r.Prio != nil {
		return errors.New("prio is only valid for MX")
	}
	return nil
}

func (p *plan) validate() error {
	if p.Version != 1 {
		return errors.New("plan version must be 1")
	}
	if len(p.Operations) == 0 || len(p.Operations) > 1000 {
		return errors.New("plan must have 1..1000 operations")
	}
	ids := map[string]bool{}
	for i := range p.Operations {
		op := &p.Operations[i]
		op.Domain = normalizeDomain(op.Domain)
		if !validHost(op.Domain, false) || !strings.Contains(op.Domain, ".") {
			return fmt.Errorf("operation %d: invalid domain", i+1)
		}
		switch op.Action {
		case "add":
			if op.ID != "" || op.Expect != nil {
				return fmt.Errorf("operation %d: add must not include id or expect", i+1)
			}
		case "edit", "delete":
			if !validID(op.ID) {
				return fmt.Errorf("operation %d: id is required", i+1)
			}
			key := op.Domain + "\x00" + op.ID
			if ids[key] {
				return fmt.Errorf("operation %d: an ID may be targeted only once per plan", i+1)
			}
			ids[key] = true
			if err := validateRecord(op.Expect, op.Domain); err != nil {
				return fmt.Errorf("operation %d expect: %w", i+1, err)
			}
		default:
			return fmt.Errorf("operation %d: action must be add, edit or delete", i+1)
		}
		if op.Action == "delete" {
			if op.Record != nil {
				return fmt.Errorf("operation %d: delete must not include record", i+1)
			}
		} else if err := validateRecord(op.Record, op.Domain); err != nil {
			return fmt.Errorf("operation %d record: %w", i+1, err)
		}
	}
	return nil
}

func (p plan) domains() []string {
	set := map[string]bool{}
	for _, op := range p.Operations {
		set[op.Domain] = true
	}
	result := make([]string, 0, len(set))
	for domain := range set {
		result = append(result, domain)
	}
	sort.Strings(result)
	return result
}

func sameRecord(a, b record) bool { return reflect.DeepEqual(a, b) }

// Complete preflight before the first write. Unknown record types still take
// part in CNAME conflict checks and are preserved in the backup.
func preflight(p plan, snapshots map[string]snapshot) error {
	state := map[string][]liveRecord{}
	for domain, snap := range snapshots {
		for _, raw := range snap.Records {
			var r liveRecord
			if json.Unmarshal(raw, &r) != nil {
				return errors.New("cannot decode snapshot record")
			}
			// Some responses include prio=0 for non-MX types; it is not writable.
			r.record = recordForWrite(r.record)
			state[domain] = append(state[domain], r)
		}
	}
	for i, op := range p.Operations {
		records := state[op.Domain]
		idx := -1
		if op.Action != "add" {
			for j := range records {
				if records[j].ID == op.ID {
					idx = j
					break
				}
			}
			if idx == -1 {
				return fmt.Errorf("operation %d: record ID not found or not visible to token", i+1)
			}
			if !sameRecord(records[idx].record, *op.Expect) {
				return fmt.Errorf("operation %d: expect does not match current record; refresh export", i+1)
			}
		}
		if op.Action == "edit" || op.Action == "delete" {
			records = append(records[:idx], records[idx+1:]...)
		}
		if op.Action != "delete" {
			for _, existing := range records {
				if sameRecord(existing.record, *op.Record) {
					return fmt.Errorf("operation %d: duplicate record already exists", i+1)
				}
				if strings.EqualFold(existing.Name, op.Record.Name) && (existing.Type == "CNAME" || op.Record.Type == "CNAME") {
					return fmt.Errorf("operation %d: CNAME cannot coexist with another record at that name", i+1)
				}
			}
			records = append(records, liveRecord{ID: op.ID, Domain: op.Domain, record: *op.Record})
		}
		state[op.Domain] = records
	}
	return nil
}

func (op operation) params() map[string]any {
	params := map[string]any{"domain": op.Domain}
	if op.ID != "" {
		params["id"] = op.ID
	}
	if op.Record != nil {
		params["name"] = op.Record.Name
		params["type"] = op.Record.Type
		params["content"] = op.Record.Content
		params["ttl"] = *op.Record.TTL
		if op.Record.Prio != nil {
			params["prio"] = *op.Record.Prio
		}
	}
	return params
}

func (op operation) method() string {
	switch op.Action {
	case "add":
		return "add-record"
	case "edit":
		return "edit-record"
	default:
		return "remove-record"
	}
}

// Short commands produce the same validated plan as batch; no separate writer.
func singleRecordPlan(command, domain, id string, desired record, snap snapshot) (plan, error) {
	p := plan{Version: 1}
	if command == "delete" && id == "" && (desired.Name == "" || desired.Type == "") {
		return p, errors.New("delete requires a nonempty name and type or an id")
	}
	if id == "" {
		if desired.Name == "" {
			desired.Name = "@"
		}
		if desired.Type == "" {
			desired.Type = "A"
		}
	}
	var matches []liveRecord
	if command != "add" {
		for _, raw := range snap.Records {
			var r liveRecord
			if json.Unmarshal(raw, &r) != nil {
				return p, errors.New("cannot decode current record")
			}
			r.record = recordForWrite(r.record)
			if id != "" && r.ID == id || id == "" && recordMatches(r.record, desired.Name, desired.Type) {
				matches = append(matches, r)
			}
		}
		if len(matches) > 1 {
			return p, errors.New("multiple matching records; specify -id")
		}
		if len(matches) == 0 && (id != "" || command == "delete") {
			return p, errors.New("record not found or not visible to this token")
		}
	}
	op := operation{Action: "add", Domain: domain}
	if len(matches) == 1 {
		existing := matches[0]
		op.ID, op.Expect, op.Action = existing.ID, &existing.record, "edit"
		if command == "delete" {
			op.Action = "delete"
		} else {
			if desired.Name == "" {
				desired.Name = existing.Name
			}
			if desired.Type == "" {
				desired.Type = existing.Type
			}
			if desired.TTL == nil {
				desired.TTL = existing.TTL
			}
			if desired.Prio == nil && desired.Type == "MX" {
				desired.Prio = existing.Prio
			}
		}
	}
	if command != "delete" {
		if desired.TTL == nil {
			value := 3600
			desired.TTL = &value
		}
		op.Record = &desired
	}
	p.Operations = []operation{op}
	if err := p.validate(); err != nil {
		return p, err
	}
	if op.Expect != nil && op.Record != nil && sameRecord(*op.Expect, *op.Record) {
		p.Operations = nil
	}
	return p, nil
}

func recordForWrite(r record) record {
	if r.Type != "MX" {
		r.Prio = nil
	}
	return r
}

func recordMatches(r record, name, kind string) bool {
	return (name == "" || strings.EqualFold(r.Name, name)) && (kind == "" || r.Type == kind)
}
