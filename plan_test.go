package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testInt(n int) *int { return &n }
func testRecord(name, content string) *record {
	return &record{Name: name, Type: "A", Content: content, TTL: testInt(300)}
}
func testAdd(domain, name, content string) operation {
	return operation{Action: "add", Domain: domain, Record: testRecord(name, content)}
}
func testPlan(ops ...operation) plan { return plan{Version: 1, Operations: ops} }
func testPlanFile(t *testing.T, p plan) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return testJSONFile(t, string(b))
}
func testJSONFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func testSnapshot(domain string, records ...liveRecord) snapshot {
	snap := snapshot{Version: 1, Domain: domain, Records: make([]json.RawMessage, 0, len(records))}
	for _, r := range records {
		b, _ := json.Marshal(r)
		snap.Records = append(snap.Records, b)
	}
	return snap
}

func TestReadPlanStrictJSON(t *testing.T) {
	base := `{"version":1,"operations":[{"action":"add","domain":"example.com","record":{"name":"@","type":"A","content":"192.0.2.1","ttl":0}}]}`
	p, err := readPlan(testJSONFile(t, base))
	if err != nil {
		t.Fatal(err)
	}
	if p.Operations[0].Record.TTL == nil || *p.Operations[0].Record.TTL != 0 {
		t.Fatal("explicit ttl=0 lost")
	}
	cases := map[string]string{
		"case alias top":    strings.Replace(base, `"version":1`, `"version":1,"Version":1`, 1),
		"case alias action": strings.Replace(base, `"action":"add"`, `"action":"delete","ACTION":"add"`, 1),
		"case alias record": strings.Replace(base, `"record":`, `"Record":`, 1),
		"case alias ttl":    strings.Replace(base, `"ttl":0`, `"TTL":0`, 1),
		"duplicate top":     strings.Replace(base, `"version":1`, `"version":1,"version":1`, 1),
		"duplicate nested":  strings.Replace(base, `"ttl":0`, `"ttl":0,"ttl":300`, 1),
		"escaped duplicate": strings.Replace(base, `"ttl":0`, `"ttl":0,"\u0074tl":300`, 1),
		"unknown top":       strings.Replace(base, `"version":1`, `"version":1,"surprise":true`, 1),
		"unknown nested":    strings.Replace(base, `"ttl":0`, `"ttl":0,"priority":10`, 1),
		"missing ttl":       strings.Replace(base, `,"ttl":0`, ``, 1),
		"null ttl":          strings.Replace(base, `"ttl":0`, `"ttl":null`, 1),
		"fractional ttl":    strings.Replace(base, `"ttl":0`, `"ttl":0.5`, 1),
		"trailing object":   base + `{}`,
		"truncated":         base[:len(base)-1],
		"array":             `[]`,
		"null":              `null`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := readPlan(testJSONFile(t, body)); err == nil {
				t.Fatal("accepted malformed or ambiguous plan")
			}
		})
	}
}

func TestValidateRecordRejectsInvalidNamesAndContent(t *testing.T) {
	for _, name := range []string{"", "example.com", "www.example.com", "www.", ".www", "a..b", "-bad", "bad-", "bad name", "é", "*bad", "_srv", strings.Repeat("x", 64)} {
		if err := validateRecord(testRecord(name, "192.0.2.1"), "example.com"); err == nil {
			t.Errorf("accepted invalid A name %q", name)
		}
	}
	for _, content := range []string{"", "999.2.3.4", "192.0.2.01", "2001:db8::1", "192.0.2.1/24", "192.0.2.1\n"} {
		if err := validateRecord(testRecord("@", content), "example.com"); err == nil {
			t.Errorf("accepted invalid A content %q", content)
		}
	}
	for _, content := range []string{"192.0.2.1", "::ffff:192.0.2.1", "fe80::1%eth0", "not-an-ip"} {
		r := testRecord("@", content)
		r.Type = "AAAA"
		if err := validateRecord(r, "example.com"); err == nil {
			t.Errorf("accepted invalid AAAA content %q", content)
		}
	}
	for _, content := range []string{"https://example.com", "bad name", "_mail.example.com", "é.example"} {
		r := testRecord("www", content)
		r.Type = "CNAME"
		if err := validateRecord(r, "example.com"); err == nil {
			t.Errorf("accepted invalid CNAME content %q", content)
		}
	}
	for _, content := range []string{"contains\nnewline", "contains\x00null", `"quoted"`, strings.Repeat("a", 65536)} {
		r := testRecord("_test", content)
		r.Type = "TXT"
		if err := validateRecord(r, "example.com"); err == nil {
			t.Errorf("accepted invalid TXT content of length %d", len(content))
		}
	}
	for _, ttl := range []*int{nil, testInt(-1)} {
		r := testRecord("@", "192.0.2.1")
		r.TTL = ttl
		if err := validateRecord(r, "example.com"); err == nil {
			t.Error("accepted missing or negative ttl")
		}
	}
	r := testRecord("@", "192.0.2.1")
	r.Prio = testInt(10)
	if err := validateRecord(r, "example.com"); err == nil {
		t.Error("accepted prio on A")
	}
	r.Type = "CAA"
	if err := validateRecord(r, "example.com"); err == nil {
		t.Error("accepted unsupported write type")
	}
}

func TestValidateRecordAcceptsExplicitTTLZeroAndMXPriority(t *testing.T) {
	cases := []record{
		{Name: "@", Type: "A", Content: "192.0.2.1", TTL: testInt(0)},
		{Name: "*", Type: "A", Content: "192.0.2.1", TTL: testInt(2147483647)},
		{Name: "*.sub", Type: "AAAA", Content: "2001:db8::1", TTL: testInt(300)},
		{Name: "_acme-challenge", Type: "TXT", Content: "unicode is fine: café", TTL: testInt(0)},
		{Name: "_service", Type: "CNAME", Content: "target.example.net.", TTL: testInt(300)},
		{Name: "@", Type: "MX", Content: "mail.example.net.", TTL: testInt(0), Prio: testInt(1)},
		{Name: "@", Type: "NS", Content: "ns.example.net", TTL: testInt(300)},
	}
	for i := range cases {
		if err := validateRecord(&cases[i], "example.com"); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
	for _, priority := range []*int{nil, testInt(0), testInt(-1), testInt(65536)} {
		r := record{Name: "@", Type: "MX", Content: "mail.example.net", TTL: testInt(0), Prio: priority}
		if err := validateRecord(&r, "example.com"); err == nil {
			t.Error("accepted invalid MX priority")
		}
	}
	op := operation{Action: "add", Domain: "example.com", Record: &record{Name: "@", Type: "MX", Content: "mail.example.net", TTL: testInt(0), Prio: testInt(10)}}
	params := op.params()
	if params["ttl"] != 0 || params["prio"] != 10 {
		t.Fatalf("MX wire params = %#v", params)
	}
	if _, ok := params["priority"]; ok {
		t.Error("incorrect priority wire key")
	}
}

func TestPlanRequiresExplicitExpectAndUniqueTargets(t *testing.T) {
	current := testRecord("@", "192.0.2.1")
	cases := map[string]plan{
		"edit missing expect":   testPlan(operation{Action: "edit", Domain: "example.com", ID: "1", Record: testRecord("@", "192.0.2.2")}),
		"delete missing expect": testPlan(operation{Action: "delete", Domain: "example.com", ID: "1"}),
		"edit missing id":       testPlan(operation{Action: "edit", Domain: "example.com", Expect: current, Record: testRecord("@", "192.0.2.2")}),
		"delete has record":     testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: current, Record: current}),
		"add has id":            testPlan(operation{Action: "add", Domain: "example.com", ID: "1", Record: current}),
		"add has expect":        testPlan(operation{Action: "add", Domain: "example.com", Expect: current, Record: current}),
		"bad action":            testPlan(operation{Action: "replace", Domain: "example.com", Record: current}),
		"invalid domain":        testPlan(testAdd("localhost", "@", "192.0.2.1")),
		"duplicate target":      testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: current}, operation{Action: "delete", Domain: "EXAMPLE.COM.", ID: "1", Expect: current}),
		"empty":                 {Version: 1},
		"wrong version":         {Version: 2, Operations: []operation{testAdd("example.com", "@", "192.0.2.1")}},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			if err := p.validate(); err == nil {
				t.Fatal("accepted unsafe plan")
			}
		})
	}
	p := testPlan(testAdd("EXAMPLE.COM.", "@", "192.0.2.1"), testAdd("b.example", "@", "192.0.2.1"), testAdd("example.com", "www", "192.0.2.1"))
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.domains(), []string{"b.example", "example.com"}) {
		t.Fatalf("domains = %v", p.domains())
	}
}

func TestPreflightRejectsStaleTargetsAndConflicts(t *testing.T) {
	current := testRecord("@", "192.0.2.1")
	snapshots := map[string]snapshot{"example.com": testSnapshot("example.com", liveRecord{ID: "1", Domain: "example.com", record: *current})}
	cname := &record{Name: "@", Type: "CNAME", Content: "target.example.net", TTL: testInt(300)}
	cases := map[string]plan{
		"stale edit":           testPlan(operation{Action: "edit", Domain: "example.com", ID: "1", Expect: testRecord("@", "192.0.2.9"), Record: testRecord("@", "192.0.2.2")}),
		"stale delete":         testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: testRecord("@", "192.0.2.9")}),
		"unknown ID":           testPlan(operation{Action: "delete", Domain: "example.com", ID: "missing", Expect: current}),
		"duplicate record":     testPlan(testAdd("example.com", "@", "192.0.2.1")),
		"CNAME conflict":       testPlan(operation{Action: "add", Domain: "example.com", Record: cname}),
		"duplicate new record": testPlan(testAdd("example.com", "www", "192.0.2.2"), testAdd("example.com", "www", "192.0.2.2")),
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			if err := preflight(p, snapshots); err == nil {
				t.Fatal("preflight accepted conflict")
			}
		})
	}
	p := testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: current}, operation{Action: "add", Domain: "example.com", Record: cname})
	if err := preflight(p, snapshots); err != nil {
		t.Fatalf("valid delete then replacement rejected: %v", err)
	}
}

func TestPreflightIgnoresNonMXPrioAndPreservesUnknownConflicts(t *testing.T) {
	current := testRecord("@", "192.0.2.1")
	live := *current
	live.Prio = testInt(0)
	p := testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: current})
	if err := preflight(p, map[string]snapshot{"example.com": testSnapshot("example.com", liveRecord{ID: "1", record: live})}); err != nil {
		t.Fatal(err)
	}
	unknown := liveRecord{ID: "2", record: record{Name: "www", Type: "CAA", Content: "0 issue example.net", TTL: testInt(300)}}
	p = testPlan(operation{Action: "add", Domain: "example.com", Record: &record{Name: "WWW", Type: "CNAME", Content: "target.example.net", TTL: testInt(300)}})
	if err := preflight(p, map[string]snapshot{"example.com": testSnapshot("example.com", unknown)}); err == nil {
		t.Fatal("unknown types must still cause CNAME conflicts")
	}
}
