package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

func encodeSafe(v any, token string) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, errors.New("cannot encode output")
	}
	if containsSecret(b, token) {
		return nil, errors.New("output contains the credential; refusing to expose or save it")
	}
	return append(b, '\n'), nil
}

// Never overwrite files or follow a leaf symlink. New files are owner-only.
func writeExclusive(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create output file (it may already exist)")
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return errors.New("cannot write output file")
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return errors.New("cannot sync output file")
	}
	if err := f.Close(); err != nil {
		return errors.New("cannot close output file")
	}
	return nil
}

type backup struct {
	Version   int                 `json:"version"`
	CreatedAt string              `json:"created_at"`
	Warning   string              `json:"warning"`
	Plan      plan                `json:"plan"`
	Snapshots map[string]snapshot `json:"snapshots"`
}

type runLog struct {
	file  *os.File
	token string
}

func startBackup(parent string, p plan, snapshots map[string]snapshot, token string) (string, *runLog, error) {
	if parent == "" {
		return "", nil, errors.New("backup directory must not be empty")
	}
	parent = filepath.Clean(parent)
	b, err := encodeSafe(backup{1, time.Now().UTC().Format(time.RFC3339Nano),
		"Only records visible to this API token. Informational backup, not an atomic rollback or import file.", p, snapshots}, token)
	if err != nil {
		return "", nil, err
	}
	// Create only one leaf; existing ancestors avoid unsynced MkdirAll links.
	if err := os.Mkdir(parent, 0700); err != nil {
		if !os.IsExist(err) {
			return "", nil, errors.New("cannot create backup directory; its parent must already exist")
		}
		info, statErr := os.Lstat(parent)
		if statErr != nil || !info.IsDir() {
			return "", nil, errors.New("backup directory must be an existing directory, not a symlink")
		}
	} else {
		ancestor, openErr := os.Open(filepath.Dir(filepath.Clean(parent)))
		if openErr != nil {
			return "", nil, errors.New("cannot open backup ancestor for sync")
		}
		syncErr := ancestor.Sync()
		closeErr := ancestor.Close()
		if syncErr != nil || closeErr != nil {
			return "", nil, errors.New("cannot sync backup ancestor directory")
		}
	}
	dir, err := os.MkdirTemp(parent, "njalla-")
	if err != nil {
		return "", nil, errors.New("cannot create private backup run directory")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return dir, nil, errors.New("cannot secure backup directory")
	}
	if err := writeExclusive(filepath.Join(dir, "backup.json"), b); err != nil {
		return dir, nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "journal.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return dir, nil, errors.New("cannot create journal")
	}
	log := &runLog{file: f, token: token}
	if err := log.append(map[string]any{"event": "prepared", "time": time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
		f.Close()
		return dir, nil, err
	}
	// Persist the run-directory entries before any DNS writes.
	d, err := os.Open(dir)
	if err != nil {
		f.Close()
		return dir, nil, errors.New("cannot open backup directory for sync")
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil || closeErr != nil {
		f.Close()
		return dir, nil, errors.New("cannot sync backup directory")
	}
	parentHandle, err := os.Open(parent)
	if err != nil {
		f.Close()
		return dir, nil, errors.New("cannot open backup parent for sync")
	}
	syncErr = parentHandle.Sync()
	closeErr = parentHandle.Close()
	if syncErr != nil || closeErr != nil {
		f.Close()
		return dir, nil, errors.New("cannot sync backup parent directory")
	}
	return dir, log, nil
}

func (log *runLog) append(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return errors.New("cannot encode journal event")
	}
	if containsSecret(b, log.token) {
		return errors.New("journal event contains credential; refusing to save it")
	}
	b = append(b, '\n')
	n, err := log.file.Write(b)
	if err != nil || n != len(b) {
		return errors.New("cannot write journal; stopping")
	}
	if err := log.file.Sync(); err != nil {
		return errors.New("cannot sync journal; stopping")
	}
	return nil
}

func outputJSON(w io.Writer, v any, token string) error {
	b, err := encodeSafe(v, token)
	if err != nil {
		return err
	}
	n, err := w.Write(b)
	if err != nil || n != len(b) {
		return errors.New("cannot write output")
	}
	return nil
}

func cacheBackupDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", errors.New("cannot locate user cache; specify -backup-dir")
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", errors.New("cannot create user cache; specify -backup-dir")
	}
	return filepath.Join(cache, "njalla-cli"), nil
}
