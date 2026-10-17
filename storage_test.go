package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permission = %o, want %o", filepath.Base(path), got, want)
	}
}

func TestWriteExclusivePrivateAndNoOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.json")
	if err := writeExclusive(path, []byte("original")); err != nil {
		t.Fatal(err)
	}
	testMode(t, path, 0600)
	if err := writeExclusive(path, []byte("replacement")); err == nil {
		t.Fatal("overwrote existing file")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "original" {
		t.Fatalf("original file changed: %q, %v", got, err)
	}
}

func TestWriteExclusiveRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{target, filepath.Join(dir, "not-created")} {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dest, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := writeExclusive(link, []byte("replacement")); err == nil {
			t.Fatal("followed symlink")
		}
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "original" {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "not-created")); !os.IsNotExist(err) {
		t.Fatalf("dangling symlink target created: %v", err)
	}
}

func TestStartBackupPrivateAndComplete(t *testing.T) {
	p := testPlan(testAdd("example.com", "www", "192.0.2.2"))
	snap := testSnapshot("example.com")
	snap.Records = []json.RawMessage{json.RawMessage(`{"id":"1","name":"@","type":"CAA","content":"0 issue example.net","ttl":0,"unknown":"preserved"}`)}
	parent := filepath.Join(t.TempDir(), "backups")
	dir, log, err := startBackup(parent, p, map[string]snapshot{"example.com": snap}, testToken)
	if err != nil {
		t.Fatal(err)
	}
	defer log.file.Close()
	testMode(t, dir, 0700)
	testMode(t, filepath.Join(dir, "backup.json"), 0600)
	testMode(t, filepath.Join(dir, "journal.jsonl"), 0600)
	data, err := os.ReadFile(filepath.Join(dir, "backup.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved backup
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || len(saved.Plan.Operations) != 1 || !bytes.Contains(data, []byte(`"unknown": "preserved"`)) {
		t.Fatal("backup omitted plan or raw record fields")
	}
	if err := log.append(map[string]any{"event": "attempt", "operation": 1}); err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(journal), []byte("\n")) {
		if !json.Valid(line) {
			t.Fatal("journal is not JSONL")
		}
	}
	if !bytes.Contains(journal, []byte(`"event":"prepared"`)) || !bytes.Contains(journal, []byte(`"event":"attempt"`)) {
		t.Fatal("missing journal events")
	}
}

func TestSecretsNeverReachOutputOrBackup(t *testing.T) {
	values := []any{map[string]any{"content": testToken}, map[string]any{testToken: "value"}, []any{map[string]any{"nested": "prefix-" + testToken + "-suffix"}}}
	for _, value := range values {
		var output bytes.Buffer
		if err := outputJSON(&output, value, testToken); err == nil || output.Len() != 0 {
			t.Fatal("credential reached output")
		}
	}
	p := testPlan(operation{Action: "add", Domain: "example.com", Record: &record{Name: "@", Type: "TXT", Content: testToken, TTL: testInt(300)}})
	parent := filepath.Join(t.TempDir(), "backups")
	if _, log, err := startBackup(parent, p, map[string]snapshot{}, testToken); err == nil {
		_ = log.file.Close()
		t.Fatal("credential-containing backup accepted")
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatal("secret rejection must occur before backup creation")
	}
}

func TestJournalRefusesSecretsAndStopsOnWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	log := &runLog{file: f, token: testToken}
	if err := log.append(map[string]string{"result": testToken}); err == nil {
		t.Fatal("journal saved credential")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 0 {
		t.Fatal("credential rejection changed journal")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := log.append(map[string]string{"event": "attempt"}); err == nil {
		t.Fatal("write failure ignored")
	}
}

type testShortWriter struct{}

func (testShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

type testBrokenWriter struct{}

func (testBrokenWriter) Write(_ []byte) (int, error) { return 0, io.ErrClosedPipe }
func TestOutputDetectsShortWritesAndErrors(t *testing.T) {
	for _, writer := range []io.Writer{testShortWriter{}, testBrokenWriter{}} {
		if err := outputJSON(writer, map[string]string{"status": "ok"}, testToken); err == nil {
			t.Fatal("output failure ignored")
		}
	}
	if containsSecret([]byte(`{"message":"innocent"}`), testToken) {
		t.Fatal("false positive credential match")
	}
	if containsSecret([]byte(strings.Repeat("x", 10)), "") {
		t.Fatal("empty token is not a secret match")
	}
}

func TestStartBackupRefusesSymlinkParentAndMissingAncestors(t *testing.T) {
	p := testPlan(testAdd("example.com", "www", "192.0.2.1"))
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, parent := range []string{link, filepath.Join(root, "missing", "child")} {
		_, log, err := startBackup(parent, p, map[string]snapshot{}, testToken)
		if err == nil {
			_ = log.file.Close()
			t.Fatalf("accepted unsafe backup parent %q", parent)
		}
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatal("backup followed parent symlink")
	}
	if _, err := os.Stat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatal("missing ancestor was created")
	}
}
