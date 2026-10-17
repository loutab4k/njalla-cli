package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const keychainService = "njalla-cli"

func validProfile(profile string) bool {
	if len(profile) == 0 || len(profile) > 64 {
		return false
	}
	for _, c := range profile {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
			return false
		}
	}
	return true
}

func loadToken(ctx context.Context, env, profile string, lookup func(context.Context, string) (string, error)) (string, string, error) {
	if env != "" {
		return env, "environment", nil
	}
	token, err := lookup(ctx, profile)
	if err != nil || token == "" {
		return "", "", errors.New("no credential: set NJALLA_API_TOKEN or run njalla-cli login -profile " + profile)
	}
	return token, "keychain", nil
}

func readKeychainToken(ctx context.Context, profile string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("Keychain requires macOS; use NJALLA_API_TOKEN")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Absolute executable path prevents PATH substitution from capturing credentials.
	data, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", keychainService, "-a", profile, "-w").Output()
	if err != nil {
		return "", errors.New("cannot read Keychain credential")
	}
	return strings.TrimSuffix(string(data), "\n"), nil
}

func loginKeychain(ctx context.Context, profile string, stdout, stderr io.Writer) error {
	if runtime.GOOS != "darwin" {
		return errors.New("login requires macOS; use NJALLA_API_TOKEN")
	}
	// -w last invokes security's hidden prompt; the token never enters argv.
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "add-generic-password", "-s", keychainService, "-a", profile, "-U", "-w")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		return errors.New("cannot save Keychain credential")
	}
	return outputJSON(stdout, map[string]any{"configured": true, "source": "keychain", "profile": profile}, "")
}
