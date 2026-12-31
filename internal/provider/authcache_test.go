package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsai41/agent-conversation-handoff/internal/registry"
)

func TestCachedAuthStatusSkipsTheRealCheckWithinTTL(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	cache := map[string]authCacheEntry{
		"claude-1": {Authenticated: true, CheckedAt: time.Now()},
	}
	saveAuthCache(authCachePath(registryPath), cache)

	calls := 0
	authenticated, err := CachedAuthStatus(registryPath, registry.Account{ID: "claude-1", Provider: "claude", Home: dir}, func() { calls++ })
	if err != nil {
		t.Fatal(err)
	}
	if !authenticated {
		t.Fatal("expected cached authenticated=true")
	}
	if calls != 0 {
		t.Fatalf("expected onChecking not to be called on a cache hit, called %d times", calls)
	}
}

func TestCachedAuthStatusRechecksAfterTTLExpires(t *testing.T) {
	// Empty PATH keeps AuthStatus from reaching a real claude/codex CLI.
	t.Setenv("PATH", "")

	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	cache := map[string]authCacheEntry{
		"claude-1": {Authenticated: true, CheckedAt: time.Now().Add(-AuthCacheTTL - time.Second)},
	}
	saveAuthCache(authCachePath(registryPath), cache)

	calls := 0
	_, err := CachedAuthStatus(registryPath, registry.Account{ID: "claude-1", Provider: "claude", Home: dir}, func() { calls++ })
	if err == nil {
		t.Fatal("expected AuthStatus to fail with no CLI on PATH")
	}
	if calls != 1 {
		t.Fatalf("expected onChecking to be called once for a stale entry, called %d times", calls)
	}
}

func TestCachedAuthStatusPersistsAFreshCheck(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	cachePath := authCachePath(registryPath)

	entry := authCacheEntry{Authenticated: false, CheckedAt: time.Now()}
	saveAuthCache(cachePath, map[string]authCacheEntry{"codex-1": entry})

	loaded := loadAuthCache(cachePath)
	got, ok := loaded["codex-1"]
	if !ok || got.Authenticated != false {
		t.Fatalf("expected persisted entry to round-trip, got %+v (ok=%v)", got, ok)
	}
}

func TestCachedAuthStatusSeesALoginRightAfterAFailedCheck(t *testing.T) {
	dir := t.TempDir()
	loggedIn := filepath.Join(dir, "logged-in")
	script := fmt.Sprintf("#!/bin/sh\n[ -e %q ]\n", loggedIn)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	registryPath := filepath.Join(dir, "accounts.json")
	account := registry.Account{ID: "codex-1", Provider: "codex", Home: dir}

	authenticated, err := CachedAuthStatus(registryPath, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	if authenticated {
		t.Fatal("expected the account to start logged out")
	}

	if err := os.WriteFile(loggedIn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	authenticated, err = CachedAuthStatus(registryPath, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !authenticated {
		t.Fatal("expected a check right after logging in to see the login, got the earlier failed result")
	}
}

func TestCachedAuthStatusIgnoresAStoredFailedCheck(t *testing.T) {
	// Empty PATH keeps AuthStatus from reaching a real claude/codex CLI.
	t.Setenv("PATH", "")

	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	saveAuthCache(authCachePath(registryPath), map[string]authCacheEntry{
		"claude-1": {Authenticated: false, CheckedAt: time.Now()},
	})

	calls := 0
	_, err := CachedAuthStatus(registryPath, registry.Account{ID: "claude-1", Provider: "claude", Home: dir}, func() { calls++ })
	if err == nil {
		t.Fatal("expected AuthStatus to fail with no CLI on PATH")
	}
	if calls != 1 {
		t.Fatalf("expected a stored failed check to be checked again, onChecking called %d times", calls)
	}
}
