package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tsai41/agent-conversation-handoff/internal/provider"
	"github.com/tsai41/agent-conversation-handoff/internal/registry"
)

const launchUsage = "usage: ach launch --account-id <id> [--cwd dir] [--prompt text | --prompt-file path] " +
	"[--permission-mode mode] [--sandbox mode] [--ask-for-approval policy] [--registry path]"

// The prompt reaches the provider CLI as one argument, and macOS caps the
// whole argument list plus environment at 1 MiB.
const maxPromptBytes = 64 * 1024

var errLaunchUsage = errors.New("invalid launch call")

func launchExitCode(err error) int {
	if errors.Is(err, errLaunchUsage) || errors.Is(err, provider.ErrInvalidOption) {
		return 2
	}
	return 1
}

func launchPrompt(inline, file string) (string, error) {
	if file == "" {
		return inline, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("prompt file is unreadable: %w", err)
	}
	prompt := strings.TrimSpace(string(raw))
	if prompt == "" {
		return "", fmt.Errorf("prompt file is empty: %s", file)
	}
	return prompt, nil
}

// loadRegistryUntouched reads the registry without registry.Load's
// .corrupt- backup, so a repeated automation call never writes beside it.
func loadRegistryUntouched(path string) (registry.Registry, error) {
	r, err := registry.Peek(path)
	if os.IsNotExist(err) {
		return registry.Registry{}, fmt.Errorf("account registry does not exist: %s", path)
	}
	if err != nil {
		return registry.Registry{}, fmt.Errorf("%w: %s", err, path)
	}
	return r, nil
}

// runLaunch never returns on success: the provider CLI replaces the process.
func runLaunch(args []string) error {
	fs := flag.NewFlagSet("launch", flag.ExitOnError)
	registryPath := fs.String("registry", defaultRegistryPath(), "")
	accountID := fs.String("account-id", "", "")
	cwd := fs.String("cwd", ".", "")
	inlinePrompt := fs.String("prompt", "", "")
	promptFile := fs.String("prompt-file", "", "")
	permissionMode := fs.String("permission-mode", "", "")
	sandbox := fs.String("sandbox", "", "")
	askForApproval := fs.String("ask-for-approval", "", "")
	fs.Parse(args)
	if *accountID == "" || fs.NArg() != 0 {
		return fmt.Errorf("%w: %s", errLaunchUsage, launchUsage)
	}
	if *inlinePrompt != "" && *promptFile != "" {
		return fmt.Errorf("%w: --prompt and --prompt-file cannot be used together", errLaunchUsage)
	}

	r, err := loadRegistryUntouched(*registryPath)
	if err != nil {
		return err
	}
	account, err := registry.FindAccount(r, *accountID)
	if err != nil {
		return err
	}
	session := provider.NewSession{
		Dir:            *cwd,
		PermissionMode: *permissionMode,
		Sandbox:        *sandbox,
		AskForApproval: *askForApproval,
	}
	if err := provider.CheckNewSession(account, session); err != nil {
		return err
	}
	session.Prompt, err = launchPrompt(*inlinePrompt, *promptFile)
	if err != nil {
		return err
	}
	if len(session.Prompt) > maxPromptBytes {
		return fmt.Errorf("prompt is larger than %d bytes; put the detail in a file and name that file in a short prompt", maxPromptBytes)
	}
	if strings.ContainsRune(session.Prompt, 0) {
		return fmt.Errorf("prompt contains a NUL byte")
	}
	// Uncached on purpose: the cached check would write auth-cache.json and
	// could report a login from five minutes ago.
	authenticated, err := provider.AuthStatus(account)
	if err != nil {
		return err
	}
	if !authenticated {
		return fmt.Errorf("account is not authenticated: %s; log in through the ach menu, then retry", account.ID)
	}
	return provider.LaunchNew(account, session)
}
