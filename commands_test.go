package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSetPreservesTTLAndIsNoOpOnRepeat(t *testing.T) {
	old := testRecord("www", "192.0.2.1")
	*old.TTL = 600
	a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", Domain: "example.com", record: *old}}}}
	c := testClient(t, a.handler(t))
	args := []string{"set", "-domain", "example.com", "-name", "www", "-type", "a", "-content", "192.0.2.2", "-apply", "-backup-dir", filepath.Join(t.TempDir(), "backups")}
	var out bytes.Buffer
	if err := run(context.Background(), args, testToken, &out, io.Discard, c); err != nil {
		t.Fatal(err)
	}
	if writes, _ := a.counts(); writes != 1 {
		t.Fatalf("writes = %d", writes)
	}
	a.mu.Lock()
	got := a.records["example.com"][0]
	a.mu.Unlock()
	if *got.TTL != 600 || got.Content != "192.0.2.2" {
		t.Fatal("TTL lost or content unchanged")
	}
	out.Reset()
	if err := run(context.Background(), args, testToken, &out, io.Discard, c); err != nil {
		t.Fatal(err)
	}
	if writes, _ := a.counts(); writes != 1 {
		t.Fatal("no-op repeated the mutation")
	}
	if testReadSummary(t, &out)["status"] != "unchanged" {
		t.Fatal("no-op not reported")
	}
}

func TestSingleRecordCommandsUseBatchSafety(t *testing.T) {
	t.Run("set dry-run", func(t *testing.T) {
		a := &testAPI{records: map[string][]liveRecord{}}
		var out bytes.Buffer
		if err := run(context.Background(), []string{"set", "-domain", "example.com", "-content", "192.0.2.1"}, testToken, &out, io.Discard, testClient(t, a.handler(t))); err != nil {
			t.Fatal(err)
		}
		if writes, _ := a.counts(); writes != 0 {
			t.Fatal("default command wrote DNS")
		}
		if testReadSummary(t, &out)["mode"] != "dry-run" {
			t.Fatal("missing dry-run")
		}
	})
	t.Run("ambiguous set", func(t *testing.T) {
		a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", record: *testRecord("www", "192.0.2.1")}, {ID: "2", record: *testRecord("www", "192.0.2.2")}}}}
		c := testClient(t, a.handler(t))
		args := []string{"set", "-domain", "example.com", "-name", "www", "-type", "A", "-content", "192.0.2.3", "-apply", "-backup-dir", filepath.Join(t.TempDir(), "backups")}
		if err := run(context.Background(), args, testToken, io.Discard, io.Discard, c); err == nil {
			t.Fatal("ambiguous set accepted")
		}
		if writes, _ := a.counts(); writes != 0 {
			t.Fatal("ambiguous command wrote")
		}
		args = append(args, "-id", "2")
		if err := run(context.Background(), args, testToken, io.Discard, io.Discard, c); err != nil {
			t.Fatal(err)
		}
		if writes, _ := a.counts(); writes != 1 {
			t.Fatal("ID did not select one record")
		}
	})
	t.Run("delete requires explicit target", func(t *testing.T) {
		for _, args := range [][]string{{"delete", "-domain", "example.com"}, {"delete", "-domain", "example.com", "-name", "www"}, {"delete", "-domain", "example.com", "-name", "", "-type", ""}, {"delete", "-domain", "example.com", "-name", "@", "-type", ""}, {"delete", "-domain", "example.com", "-id", "1", "-name", "wrong", "-type", "TXT"}} {
			if err := run(context.Background(), args, testToken, io.Discard, io.Discard, nil); err == nil {
				t.Fatal("implicit delete accepted")
			}
		}
		a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", record: *testRecord("old", "192.0.2.1")}}}}
		c := testClient(t, a.handler(t))
		args := []string{"delete", "-domain", "example.com", "-id", "1", "-apply", "-backup-dir", filepath.Join(t.TempDir(), "backups")}
		if err := run(context.Background(), args, testToken, io.Discard, io.Discard, c); err != nil {
			t.Fatal(err)
		}
		if writes, methods := a.counts(); writes != 1 || methods[len(methods)-1] != "list-records" {
			t.Fatal("delete bypassed verification")
		}
	})
}

func TestSinglePlanZeroTTLAndMXPriority(t *testing.T) {
	zero, priority := 0, 10
	snap := snapshot{Records: []json.RawMessage{}}
	p, err := singleRecordPlan("set", "example.com", "", record{Name: "@", Type: "MX", Content: "mail.example.net.", TTL: &zero, Prio: &priority}, snap)
	if err != nil {
		t.Fatal(err)
	}
	if *p.Operations[0].Record.TTL != 0 || *p.Operations[0].Record.Prio != 10 {
		t.Fatal("explicit values lost")
	}
}

func TestListFilteringPreservesRawFields(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		testReply(w, json.RawMessage(`{"records":[{"id":"1","name":"WWW","type":"A","content":"192.0.2.1","ttl":300,"extra":true},{"id":"2","name":"www","type":"TXT","content":"verify","ttl":300}]}`))
	})
	var out bytes.Buffer
	if err := run(context.Background(), []string{"list", "-domain", "example.com", "-name", "www", "-type", "a"}, testToken, &out, io.Discard, c); err != nil {
		t.Fatal(err)
	}
	var got snapshot
	if json.Unmarshal(out.Bytes(), &got) != nil || len(got.Records) != 1 {
		t.Fatalf("filter lost raw fields: %s", out.String())
	}
	var fields map[string]any
	if json.Unmarshal(got.Records[0], &fields) != nil || fields["extra"] != true {
		t.Fatal("unknown record field lost")
	}
}

func TestDomainsAndInvalidCommandFlags(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Method string }
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Method != "list-domains" {
			t.Error("wrong domains method")
		}
		testReply(w, map[string]any{"domains": []any{map[string]string{"name": "example.com"}}})
	})
	var out bytes.Buffer
	if err := run(context.Background(), []string{"domains"}, testToken, &out, io.Discard, c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "example.com") {
		t.Fatal("domain omitted")
	}
	for _, args := range [][]string{{"set", "-domain", "example.com"}, {"set", "-domain", "example.com", "-content", "192.0.2.1", "-ttl", "-1"}, {"delete", "-domain", "example.com", "-id", "1", "-content", testToken}, {"login", "-profile", "-bad/../profile"}} {
		if err := run(context.Background(), args, testToken, io.Discard, io.Discard, c); err == nil || strings.Contains(err.Error(), testToken) {
			t.Fatal("invalid flags accepted or leaked")
		}
	}
}

func TestCredentialEnvironmentPrecedenceAndErrors(t *testing.T) {
	called := false
	lookup := func(context.Context, string) (string, error) { called = true; return "", errors.New(testToken) }
	token, source, err := loadToken(context.Background(), testToken, "default", lookup)
	if err != nil || called || token != testToken || source != "environment" {
		t.Fatal("environment precedence changed")
	}
	_, _, err = loadToken(context.Background(), "", "default", lookup)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatal("Keychain error not sanitized")
	}
	lookup = func(_ context.Context, profile string) (string, error) {
		if profile != "product-two" {
			t.Error("profile lost")
		}
		return testToken, nil
	}
	token, source, err = loadToken(context.Background(), "", "product-two", lookup)
	if err != nil || token != testToken || source != "keychain" {
		t.Fatal("profile credential not loaded")
	}
	for _, profile := range []string{"", "spaces here", "../default", "abc\n"} {
		if validProfile(profile) {
			t.Fatalf("invalid profile %q", profile)
		}
	}
	if !reflect.DeepEqual(filterRecords(snapshot{}, "missing", "TXT").Records, []json.RawMessage{}) {
		t.Fatal("empty filtered records must be an array")
	}
}
