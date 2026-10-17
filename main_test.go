package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// An in-process model, never a real Njalla endpoint. It reflects successful
// writes so per-operation rechecks and post-delete verification see live state.
type testAPI struct {
	mu          sync.Mutex
	records     map[string][]liveRecord
	methods     []string
	writes      int
	failWrite   int
	failure     string
	beforeWrite func()
	beforeList  func(int)
	lists       int
}

func (a *testAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var params struct {
			Domain string `json:"domain"`
			ID     string `json:"id"`
			record
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.methods = append(a.methods, req.Method)
		if req.Method == "list-records" {
			a.lists++
			if a.beforeList != nil {
				a.beforeList(a.lists)
			}
			records := a.records[params.Domain]
			if records == nil {
				records = []liveRecord{}
			}
			testReply(w, map[string]any{"records": records})
			return
		}
		a.writes++
		if a.beforeWrite != nil {
			a.beforeWrite()
		}
		if a.failWrite == a.writes {
			switch a.failure {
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
			case "bad-result":
				testReply(w, map[string]string{"status": "unexpected"})
			case "delete-not-removed":
				testReply(w, map[string]any{"status": "error", "records": a.records[params.Domain]})
			default:
				t.Errorf("unknown failure mode %q", a.failure)
				w.WriteHeader(500)
			}
			return
		}
		switch req.Method {
		case "add-record":
			rec := liveRecord{ID: fmt.Sprintf("new-%d", a.writes), Domain: params.Domain, record: params.record}
			a.records[params.Domain] = append(a.records[params.Domain], rec)
			testReply(w, rec)
		case "edit-record", "remove-record":
			for i, rec := range a.records[params.Domain] {
				if rec.ID != params.ID {
					continue
				}
				if req.Method == "edit-record" {
					rec.record = params.record
					a.records[params.Domain][i] = rec
					testReply(w, rec)
				} else {
					a.records[params.Domain] = append(a.records[params.Domain][:i], a.records[params.Domain][i+1:]...)
					testReply(w, map[string]any{"status": "ok", "records": []liveRecord{rec}})
				}
				return
			}
			t.Error("write targeted missing mock ID")
			w.WriteHeader(500)
		default:
			t.Errorf("unexpected method %q", req.Method)
			w.WriteHeader(400)
		}
	}
}
func (a *testAPI) counts() (int, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes, append([]string(nil), a.methods...)
}
func testReadSummary(t *testing.T, b *bytes.Buffer) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(b.Bytes(), &result); err != nil {
		t.Fatalf("invalid summary %q: %v", b.String(), err)
	}
	return result
}

func TestBatchDefaultIsDryRun(t *testing.T) {
	a := &testAPI{records: map[string][]liveRecord{}}
	c := testClient(t, a.handler(t))
	p := testPlan(testAdd("example.com", "www", "192.0.2.1"))
	backupDir := filepath.Join(t.TempDir(), "must-not-exist")
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"batch", "-plan", testPlanFile(t, p), "-backup-dir", backupDir}, testToken, &stdout, &stderr, c)
	if err != nil {
		t.Fatal(err)
	}
	writes, methods := a.counts()
	if writes != 0 || !reflect.DeepEqual(methods, []string{"list-records"}) {
		t.Fatalf("dry-run requests = %v", methods)
	}
	if testReadSummary(t, &stdout)["mode"] != "dry-run" {
		t.Fatal("missing dry-run label")
	}
	if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
		t.Fatal("dry-run created a backup")
	}
}

func TestAllPreflightCompletesBeforeAnyWrite(t *testing.T) {
	a := &testAPI{records: map[string][]liveRecord{"z.example": {{ID: "9", Domain: "z.example", record: *testRecord("@", "192.0.2.9")}}}}
	c := testClient(t, a.handler(t))
	p := testPlan(testAdd("a.example", "www", "192.0.2.1"), operation{Action: "delete", Domain: "z.example", ID: "9", Expect: testRecord("@", "192.0.2.8")})
	parent := filepath.Join(t.TempDir(), "backups")
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, p, true, parent, &stdout, &stderr); err == nil {
		t.Fatal("stale second operation accepted")
	}
	writes, methods := a.counts()
	if writes != 0 || !reflect.DeepEqual(methods, []string{"list-records", "list-records"}) {
		t.Fatalf("preflight wrote or skipped a zone: %v", methods)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatal("failed preflight created a backup")
	}
}

func TestBatchBackupAndJournalPrecedeMutation(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "backups")
	a := &testAPI{records: map[string][]liveRecord{}}
	checked := false
	a.beforeWrite = func() {
		dirs, err := filepath.Glob(filepath.Join(parent, "njalla-*"))
		if err != nil || len(dirs) != 1 {
			t.Error("no unique backup directory before mutation")
			return
		}
		testMode(t, dirs[0], 0700)
		for _, name := range []string{"backup.json", "journal.jsonl"} {
			testMode(t, filepath.Join(dirs[0], name), 0600)
		}
		b, err := os.ReadFile(filepath.Join(dirs[0], "backup.json"))
		if err != nil || !json.Valid(b) {
			t.Error("backup not readable before mutation")
		}
		journal, err := os.ReadFile(filepath.Join(dirs[0], "journal.jsonl"))
		if err != nil || !bytes.Contains(journal, []byte(`"event":"attempt"`)) {
			t.Error("attempt not persisted before mutation")
		}
		checked = true
	}
	c := testClient(t, a.handler(t))
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, testPlan(testAdd("example.com", "www", "192.0.2.1")), true, parent, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	_, _ = a.counts() // Synchronize with the handler before inspecting its flag.
	if !checked {
		t.Fatal("mutation did not check backup")
	}
	if testReadSummary(t, &stdout)["acknowledged_operations"] != float64(1) {
		t.Fatal("missing acknowledgement")
	}
}

func TestBatchExplicitEditAndDelete(t *testing.T) {
	one, two := testRecord("@", "192.0.2.1"), testRecord("old", "192.0.2.2")
	a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", Domain: "example.com", record: *one}, {ID: "2", Domain: "example.com", record: *two}}}}
	c := testClient(t, a.handler(t))
	p := testPlan(operation{Action: "edit", Domain: "example.com", ID: "1", Expect: one, Record: testRecord("@", "192.0.2.3")}, operation{Action: "delete", Domain: "example.com", ID: "2", Expect: two})
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, p, true, filepath.Join(t.TempDir(), "backups"), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	writes, _ := a.counts()
	if writes != 2 || testReadSummary(t, &stdout)["acknowledged_operations"] != float64(2) {
		t.Fatal("edit/delete not acknowledged")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.records["example.com"]) != 1 || a.records["example.com"][0].Content != "192.0.2.3" {
		t.Fatal("wrong records were changed")
	}
}

func TestBatchStopsOnPartialFailureWithoutRetry(t *testing.T) {
	for _, failure := range []string{"http500", "timeout", "connection-close", "bad-result"} {
		t.Run(failure, func(t *testing.T) {
			a := &testAPI{records: map[string][]liveRecord{}, failWrite: 2, failure: failure}
			c := testClient(t, a.handler(t))
			c.http.Timeout = 100 * time.Millisecond
			p := testPlan(testAdd("example.com", "one", "192.0.2.1"), testAdd("example.com", "two", "192.0.2.2"), testAdd("example.com", "three", "192.0.2.3"))
			var stdout, stderr bytes.Buffer
			err := executeBatch(context.Background(), c, p, true, filepath.Join(t.TempDir(), "backups"), &stdout, &stderr)
			if err == nil {
				t.Fatal("mutation failure ignored")
			}
			writes, _ := a.counts()
			if writes != 2 {
				t.Fatalf("expected exactly two attempts, got %d", writes)
			}
			summary := testReadSummary(t, &stdout)
			if summary["status"] != "stopped" || summary["acknowledged_operations"] != float64(1) || summary["stopped_at_operation"] != float64(2) || summary["current_operation_may_have_applied"] != true {
				t.Fatalf("incorrect failure summary: %#v", summary)
			}
		})
	}
}

func TestBatchRechecksImmediatelyBeforeWriting(t *testing.T) {
	old := testRecord("@", "192.0.2.1")
	a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", record: *old}}}}
	a.beforeList = func(n int) {
		if n == 2 {
			a.records["example.com"][0].Content = "192.0.2.9"
		}
	}
	c := testClient(t, a.handler(t))
	p := testPlan(operation{Action: "edit", Domain: "example.com", ID: "1", Expect: old, Record: testRecord("@", "192.0.2.2")})
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, p, true, filepath.Join(t.TempDir(), "backups"), &stdout, &stderr); err == nil {
		t.Fatal("concurrent edit ignored")
	}
	writes, _ := a.counts()
	if writes != 0 || testReadSummary(t, &stdout)["current_operation_may_have_applied"] != false {
		t.Fatal("stale pre-write check issued a mutation")
	}
}

func TestBatchBackupFailurePreventsMutation(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(parent, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &testAPI{records: map[string][]liveRecord{}}
	c := testClient(t, a.handler(t))
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, testPlan(testAdd("example.com", "www", "192.0.2.1")), true, parent, &stdout, &stderr); err == nil {
		t.Fatal("backup failure ignored")
	}
	if writes, _ := a.counts(); writes != 0 {
		t.Fatal("mutation happened after backup failure")
	}
}

func TestRunValidationIsOfflineAndRejectsUnsupportedFlags(t *testing.T) {
	p := testPlan(testAdd("example.com", "www", "192.0.2.1"))
	path := testPlanFile(t, p)
	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"validate", "-plan", path}, "", &stdout, &stderr, nil); err != nil {
		t.Fatal(err)
	}
	if testReadSummary(t, &stdout)["network_used"] != false {
		t.Fatal("validate must be offline")
	}
	for _, args := range [][]string{{"validate", "-plan", path, "-apply"}, {"list", "-domain", "example.com", "-token", testToken}, {"batch", "-plan", path, "-domain", "example.com"}, {"unknown"}, {"list", "example.com"}} {
		stdout.Reset()
		stderr.Reset()
		err := run(context.Background(), args, testToken, &stdout, &stderr, nil)
		if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(stderr.String(), testToken) {
			t.Fatalf("invalid arguments accepted or exposed: %v", err)
		}
	}
}

func TestRunExportPreservesRawFieldsAndRefusesOverwrite(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		testReply(w, json.RawMessage(`{"records":[{"id":"1","type":"CAA","name":"@","ttl":0,"content":"0 issue example.net","extra":"keep"}]}`))
	})
	path := filepath.Join(t.TempDir(), "export.json")
	var stdout, stderr bytes.Buffer
	args := []string{"export", "-domain", "EXAMPLE.COM.", "-out", path}
	if err := run(context.Background(), args, testToken, &stdout, &stderr, c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(`"extra": "keep"`)) {
		t.Fatal("export lost raw field")
	}
	testMode(t, path, 0600)
	if err := run(context.Background(), args, testToken, io.Discard, io.Discard, c); err == nil {
		t.Fatal("export overwrote existing file")
	}
	again, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("existing export was changed")
	}
}

func TestBatchDeleteVerifiesAbsenceBeforeAcknowledgement(t *testing.T) {
	old := testRecord("@", "192.0.2.1")
	a := &testAPI{records: map[string][]liveRecord{"example.com": {{ID: "1", record: *old}}}, failWrite: 1, failure: "delete-not-removed"}
	c := testClient(t, a.handler(t))
	p := testPlan(operation{Action: "delete", Domain: "example.com", ID: "1", Expect: old}, testAdd("example.com", "www", "192.0.2.2"))
	var stdout, stderr bytes.Buffer
	if err := executeBatch(context.Background(), c, p, true, filepath.Join(t.TempDir(), "backups"), &stdout, &stderr); err == nil {
		t.Fatal("unconfirmed deletion was acknowledged")
	}
	writes, methods := a.counts()
	if writes != 1 || len(methods) != 4 || methods[3] != "list-records" {
		t.Fatalf("unexpected deletion verification requests: %v", methods)
	}
	summary := testReadSummary(t, &stdout)
	if summary["acknowledged_operations"] != float64(0) || summary["current_operation_may_have_applied"] != true {
		t.Fatalf("incorrect deletion failure summary: %#v", summary)
	}
}
