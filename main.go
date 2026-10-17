package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const version = "0.2.0"

const help = `njalla-cli ` + version + ` — Njalla DNS with change previews

  njalla-cli domains [-profile default]
  njalla-cli list   -domain example.com [-name www] [-type A]
  njalla-cli set    -domain example.com -name www -type A -content 192.0.2.20
  njalla-cli set    -domain example.com -name www -type A -content 192.0.2.20 -apply
  njalla-cli add    -domain example.com -name www -type A -content 192.0.2.21 -apply
  njalla-cli delete -domain example.com -id RECORD_ID -apply
  njalla-cli export -domain example.com -out records.json
  njalla-cli batch  -plan changes.json [-apply] [-backup-dir ./backups]
  njalla-cli validate -plan changes.json
  njalla-cli login  [-profile default]
  njalla-cli auth   [-profile default]

Flags go after the command. Output is JSON. Mutations default to dry-run.
set preserves existing TTL/priority unless supplied; new records default to TTL 3600.
Multiple records at the same name/type require -id for set/delete.
NJALLA_API_TOKEN overrides macOS Keychain profile (service njalla-cli).
login prompts once using macOS security; no token in arguments or config files.
help/version/validate work offline. auth checks local credentials, not API permissions.
Applied changes save private backups/journals in the user cache unless -backup-dir is set.
Batch is NOT atomic. No automatic mutation retry or rollback.
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	token := os.Getenv("NJALLA_API_TOKEN")
	if err := run(ctx, os.Args[1:], token, os.Stdout, os.Stderr, nil); err != nil {
		message := err.Error()
		if token != "" {
			message = strings.ReplaceAll(message, token, "[REDACTED]")
		}
		fmt.Fprintln(os.Stderr, "Error:", message)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, token string, stdout, stderr io.Writer, injected *apiClient) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(stdout, help)
		return err
	}
	if args[0] == "version" {
		_, err := io.WriteString(stdout, "njalla-cli "+version+"\n")
		return err
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	domain := fs.String("domain", "", "zone name")
	name := fs.String("name", "", "relative record name")
	kind := fs.String("type", "", "DNS record type")
	content := fs.String("content", "", "record content")
	id := fs.String("id", "", "record ID")
	ttl := fs.Int("ttl", -1, "TTL; preserve existing or default to 3600")
	prio := fs.Int("prio", -1, "MX priority")
	out := fs.String("out", "", "new JSON output path")
	planFile := fs.String("plan", "", "JSON operations file")
	apply := fs.Bool("apply", false, "perform writes after backup")
	backupDir := fs.String("backup-dir", "", "backup directory; default user cache")
	profile := fs.String("profile", "default", "macOS Keychain account")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, e := io.WriteString(stdout, help)
			return e
		}
		return errors.New("invalid command flags; use help")
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments; flags go after the command")
	}
	allowed := map[string]string{
		"domains": "profile", "login": "profile", "auth": "profile",
		"list": "domain name type out profile", "export": "domain out profile",
		"batch": "plan apply backup-dir profile", "validate": "plan",
		"set":    "domain name type content id ttl prio apply backup-dir profile",
		"add":    "domain name type content ttl prio apply backup-dir profile",
		"delete": "domain name type id apply backup-dir profile",
	}
	flags, ok := allowed[args[0]]
	if !ok {
		return errors.New("unknown command; use help")
	}
	seen := map[string]bool{}
	invalid := false
	fs.Visit(func(f *flag.Flag) {
		seen[f.Name] = true
		if !strings.Contains(" "+flags+" ", " "+f.Name+" ") {
			invalid = true
		}
	})
	if invalid {
		return errors.New("flag is not supported for this command")
	}
	if !validProfile(*profile) {
		return errors.New("profile must contain 1..64 ASCII letters, digits, dots, hyphens or underscores")
	}
	if args[0] == "login" {
		return loginKeychain(ctx, *profile, stdout, stderr)
	}
	if args[0] == "auth" {
		credential, source, err := loadToken(ctx, token, *profile, readKeychainToken)
		if err != nil {
			return err
		}
		if _, err := newAPIClient(credential); err != nil {
			return err
		}
		return outputJSON(stdout, map[string]any{"configured": true, "source": source, "profile": *profile, "network_used": false}, credential)
	}
	var p plan
	if args[0] == "batch" || args[0] == "validate" {
		if *planFile == "" {
			return errors.New("-plan is required")
		}
		var err error
		p, err = readPlan(*planFile)
		if err != nil {
			return err
		}
		if _, err := encodeSafe(p, token); err != nil {
			return err
		}
		if args[0] == "validate" {
			return outputJSON(stdout, map[string]any{"status": "valid", "operations": len(p.Operations), "network_used": false}, token)
		}
	} else if args[0] != "domains" {
		*domain = normalizeDomain(*domain)
		if !validHost(*domain, false) || !strings.Contains(*domain, ".") {
			return errors.New("-domain must be a valid ASCII zone name")
		}
		if args[0] == "export" && *out == "" {
			return errors.New("export requires -out")
		}
	}
	if (args[0] == "set" || args[0] == "add") && !seen["content"] {
		return errors.New("-content is required")
	}
	if args[0] == "delete" && *id == "" && (*name == "" || *kind == "") {
		return errors.New("delete requires -id or both -name and -type")
	}
	if args[0] == "delete" && *id != "" && (seen["name"] || seen["type"]) {
		return errors.New("delete accepts either -id or -name and -type, not both")
	}
	if seen["ttl"] && *ttl < 0 || seen["prio"] && *prio < 0 {
		return errors.New("ttl and prio must not be negative")
	}
	c := injected
	if c == nil {
		credential, _, err := loadToken(ctx, token, *profile, readKeychainToken)
		if err != nil {
			return err
		}
		c, err = newAPIClient(credential)
		if err != nil {
			return err
		}
	}
	if _, err := encodeSafe(p, c.token); err != nil {
		return err
	}
	if args[0] == "domains" {
		var result struct {
			Domains *[]json.RawMessage `json:"domains"`
		}
		if err := c.call(ctx, "list-domains", map[string]string{}, &result); err != nil {
			return err
		}
		if result.Domains == nil {
			return errors.New("list-domains response has no domains array")
		}
		return outputJSON(stdout, result, c.token)
	}
	if args[0] == "list" || args[0] == "export" {
		snap, err := c.list(ctx, *domain)
		if err != nil {
			return err
		}
		if args[0] == "list" {
			snap = filterRecords(snap, *name, strings.ToUpper(*kind))
		}
		if *out == "" {
			return outputJSON(stdout, snap, c.token)
		}
		b, err := encodeSafe(snap, c.token)
		if err != nil {
			return err
		}
		if err := writeExclusive(*out, b); err != nil {
			return err
		}
		return outputJSON(stdout, map[string]any{"status": "exported", "records": len(snap.Records)}, c.token)
	}
	if args[0] != "batch" {
		desired := record{Name: *name, Type: strings.ToUpper(*kind), Content: *content}
		if seen["ttl"] {
			desired.TTL = ttl
		}
		if seen["prio"] {
			desired.Prio = prio
		}
		if _, err := encodeSafe(desired, c.token); err != nil {
			return err
		}
		current, err := c.list(ctx, *domain)
		if err != nil {
			return err
		}
		p, err = singleRecordPlan(args[0], *domain, *id, desired, current)
		if err != nil {
			return err
		}
		if len(p.Operations) == 0 {
			return outputJSON(stdout, map[string]any{"status": "unchanged", "domain": *domain, "mode": "no-op"}, c.token)
		}
	}
	if *backupDir == "" && *apply {
		var err error
		*backupDir, err = cacheBackupDir()
		if err != nil {
			return err
		}
	}
	return executeBatch(ctx, c, p, *apply, *backupDir, stdout, stderr)
}

func fetchAll(ctx context.Context, c *apiClient, p plan) (map[string]snapshot, error) {
	result := map[string]snapshot{}
	for _, domain := range p.domains() {
		snap, err := c.list(ctx, domain)
		if err != nil {
			return nil, err
		}
		result[domain] = snap
	}
	return result, nil
}

func executeBatch(ctx context.Context, c *apiClient, p plan, apply bool, backupDir string, stdout, stderr io.Writer) error {
	snapshots, err := fetchAll(ctx, c, p)
	if err != nil {
		return err
	}
	if err := preflight(p, snapshots); err != nil {
		return err
	}
	preview := map[string]any{"mode": "dry-run", "operations": p.Operations,
		"warning": "Only records visible to this token are checked. No writes performed. Batch is not atomic."}
	if !apply {
		return outputJSON(stdout, preview, c.token)
	}
	if ctx.Err() != nil {
		return errors.New("cancelled before any writes")
	}
	dir, log, err := startBackup(backupDir, p, snapshots, c.token)
	if err != nil {
		return err
	}
	defer log.file.Close()
	// The path is JSON-escaped and checked for token contents, not raw terminal data.
	if err := outputJSON(stderr, map[string]any{"backup_directory": dir, "status": "prepared"}, c.token); err != nil {
		return err
	}
	completed := 0
	for i, op := range p.Operations {
		// Recheck each target immediately before the request. This is optimistic
		// concurrency only: Njalla has no compare-and-swap or transaction endpoint.
		current, err := c.list(ctx, op.Domain)
		if err == nil {
			err = preflight(plan{Version: 1, Operations: []operation{op}}, map[string]snapshot{op.Domain: current})
		}
		if err != nil {
			return batchFailure(stdout, log, c.token, completed, i+1, false, "pre-write check failed: "+err.Error())
		}
		if ctx.Err() != nil {
			return batchFailure(stdout, log, c.token, completed, i+1, false, "cancelled before request")
		}
		if err := log.append(map[string]any{"event": "attempt", "operation": i + 1, "action": op.Action, "domain": op.Domain, "time": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
			return batchFailure(stdout, log, c.token, completed, i+1, false, err.Error())
		}
		var result json.RawMessage
		err = c.call(ctx, op.method(), op.params(), &result)
		if err == nil {
			err = checkMutationResult(op, result)
		}
		if err == nil && op.Action == "delete" {
			// The public sources do not establish the status string or whether
			// result.records means removed or remaining records. Check live state.
			var after snapshot
			after, err = c.list(ctx, op.Domain)
			if err == nil {
				for _, raw := range after.Records {
					var r liveRecord
					if json.Unmarshal(raw, &r) != nil || r.ID == op.ID {
						err = errors.New("deleted ID is still present or deletion verification failed")
						break
					}
				}
			}
		}
		if err != nil {
			return batchFailure(stdout, log, c.token, completed, i+1, true, err.Error())
		}
		completed++
		if err := log.append(map[string]any{"event": "acknowledged", "operation": i + 1, "result": result}); err != nil {
			return batchFailure(stdout, log, c.token, completed, i+1, false, "API acknowledged the change but journal update failed; inspect current DNS")
		}
	}
	summary := map[string]any{"status": "applied", "acknowledged_operations": completed,
		"warning": "API acknowledgements only; DNS propagation is not verified. Keep backup.json and journal.jsonl."}
	if err := log.append(summary); err != nil {
		return batchFailure(stdout, log, c.token, completed, completed, false, err.Error())
	}
	return outputJSON(stdout, summary, c.token)
}

func checkMutationResult(op operation, result json.RawMessage) error {
	if op.Action == "delete" {
		var response struct {
			Records *[]json.RawMessage `json:"records"`
			Status  string             `json:"status"`
		}
		if json.Unmarshal(result, &response) != nil || response.Records == nil || response.Status == "" {
			return errors.New("unexpected delete result; outcome may be unknown")
		}
		return nil
	}
	var r liveRecord
	if json.Unmarshal(result, &r) != nil || !validID(r.ID) || r.Type == "" || r.Name == "" {
		return errors.New("invalid mutation result; outcome may be unknown")
	}
	if op.Action == "edit" && r.ID != op.ID {
		return errors.New("edit result ID mismatch; inspect current DNS")
	}
	if r.Domain != "" && normalizeDomain(r.Domain) != op.Domain {
		return errors.New("mutation result domain mismatch; inspect current DNS")
	}
	r.record = recordForWrite(r.record)
	if !sameRecord(r.record, *op.Record) {
		return errors.New("API returned different record values; inspect current DNS before continuing")
	}
	return nil
}

func batchFailure(stdout io.Writer, log *runLog, token string, completed, operation int, unknown bool, reason string) error {
	summary := map[string]any{"status": "stopped", "acknowledged_operations": completed,
		"stopped_at_operation": operation, "current_operation_may_have_applied": unknown,
		"reason": reason, "next_step": "Inspect live DNS and journal before preparing a new plan. Do not blindly rerun the batch."}
	journalErr := log.append(summary)
	outputErr := outputJSON(stdout, summary, token)
	if journalErr != nil || outputErr != nil {
		return fmt.Errorf("batch stopped; %d operations acknowledged, current outcome uncertain=%t; report/journal could not be fully saved", completed, unknown)
	}
	return fmt.Errorf("batch stopped; %d operations acknowledged, current outcome uncertain=%t", completed, unknown)
}
