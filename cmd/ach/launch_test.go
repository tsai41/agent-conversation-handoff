package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// fakeProviderScript stands in for claude and codex. It answers the auth
// status subcommands, where an inherited ANTHROPIC_API_KEY counts as logged
// in the way it does for the real claude, and for anything else records how
// it was started into record/launch, one file per argument so a multi-line
// prompt stays exact.
func fakeProviderScript(record string) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
record=%q
if [ "$1 $2" = 'auth status' ] || [ "$1 $2" = 'login status' ]; then
  [ -e "$record/unauthenticated" ] && [ -z "$ANTHROPIC_API_KEY" ] && exit 1
  exit 0
fi
mkdir -p "$record/launch"
printf '%%s' "${0##*/}" > "$record/launch/command"
printf '%%s' "${CLAUDE_CONFIG_DIR-<unset>}" > "$record/launch/claude-home"
printf '%%s' "${CODEX_HOME-<unset>}" > "$record/launch/codex-home"
printf '%%s' "${ANTHROPIC_API_KEY-<unset>}" > "$record/launch/api-key"
pwd -P > "$record/launch/pwd"
printf '%%s' "$#" > "$record/launch/argc"
i=0
for arg in "$@"; do
  printf '%%s' "$arg" > "$record/launch/arg-$i"
  i=$((i+1))
done
`, record)
}

type launchFixture struct {
	home         string
	fakeBin      string
	record       string
	registryPath string
	project      string
	customClaude string
	archivedHome string
	codexHome    string
	// callerEnv is added to the environment ach is run with.
	callerEnv []string
}

func newLaunchFixture(t *testing.T) launchFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := launchFixture{
		home:         filepath.Join(root, "home"),
		record:       filepath.Join(root, "record"),
		registryPath: filepath.Join(root, "config", "accounts.json"),
		project:      filepath.Join(root, "project"),
	}
	f.fakeBin = filepath.Join(f.home, "bin")
	f.customClaude = filepath.Join(f.home, ".claude-2")
	f.archivedHome = filepath.Join(f.home, ".claude-3")
	f.codexHome = filepath.Join(f.home, ".codex")
	for _, dir := range []string{f.fakeBin, f.record, filepath.Dir(f.registryPath), f.project, filepath.Join(f.home, ".claude"), f.customClaude, f.archivedHome, f.codexHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(f.fakeBin, name), []byte(fakeProviderScript(f.record)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	registryJSON := fmt.Sprintf(`{
  "version": 1,
  "next_number": {"claude": 4, "codex": 2},
  "accounts": [
    {"id": "claude-1", "provider": "claude", "number": 1, "home": %q, "alias": ""},
    {"id": "claude-2", "provider": "claude", "number": 2, "home": %q, "alias": "work"},
    {"id": "claude-3", "provider": "claude", "number": 3, "home": %q, "alias": "", "archived": true},
    {"id": "codex-1", "provider": "codex", "number": 1, "home": %q, "alias": ""}
  ]
}
`, filepath.Join(f.home, ".claude"), f.customClaude, f.archivedHome, f.codexHome)
	if err := os.WriteFile(f.registryPath, []byte(registryJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f launchFixture) run(t *testing.T, binary, path string, args ...string) (output string, exitCode int) {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"launch", "--registry", f.registryPath}, args...)...)
	cmd.Dir = f.project
	cmd.Env = append(os.Environ(), "HOME="+f.home, "PATH="+path, "CLAUDE_CONFIG_DIR=/wrong", "CODEX_HOME=/wrong")
	cmd.Env = append(cmd.Env, f.callerEnv...)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("could not run ach: %v\n%s", err, out)
	}
	return string(out), exitCode
}

func (f launchFixture) recorded(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.record, "launch", name))
	if err != nil {
		t.Fatalf("the provider CLI was not launched: %v", err)
	}
	return strings.TrimSuffix(string(raw), "\n")
}

func (f launchFixture) recordedArgs(t *testing.T) []string {
	t.Helper()
	count, err := strconv.Atoi(f.recorded(t, "argc"))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{}
	for i := range count {
		raw, err := os.ReadFile(filepath.Join(f.record, "launch", "arg-"+strconv.Itoa(i)))
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, string(raw))
	}
	return args
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func buildAch(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "ach")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}
	return binary
}

func TestLaunchStartsAFreshConversationOnTheNamedAccount(t *testing.T) {
	binary := buildAch(t)
	const multiLinePrompt = "Split out the parser work.\n\n- keep the public API\n- \"quote\" and $HOME stay literal"

	tests := []struct {
		name string
		// args may use {project}, {other} and {promptFile}.
		args           []string
		wantCommand    string
		wantClaudeHome func(launchFixture) string
		wantCodexHome  func(launchFixture) string
		wantDir        func(launchFixture, string) string
		wantArgs       []string
	}{
		{
			name:           "claude custom home with a prompt file and a permission mode",
			args:           []string{"--account-id", "claude-2", "--cwd", "{other}", "--prompt-file", "{promptFile}", "--permission-mode", "plan"},
			wantCommand:    "claude",
			wantClaudeHome: func(f launchFixture) string { return f.customClaude },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(_ launchFixture, other string) string { return other },
			wantArgs:       []string{"--permission-mode", "plan", "--", multiLinePrompt},
		},
		{
			name:           "claude default home in the current directory with no prompt",
			args:           []string{"--account-id", "claude-1"},
			wantCommand:    "claude",
			wantClaudeHome: func(launchFixture) string { return "<unset>" },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(f launchFixture, _ string) string { return f.project },
			wantArgs:       []string{},
		},
		{
			name:           "claude with a session name, a permission mode and a prompt",
			args:           []string{"--account-id", "claude-2", "--prompt", "run the tests", "--permission-mode", "plan", "--name", "X Y"},
			wantCommand:    "claude",
			wantClaudeHome: func(f launchFixture) string { return f.customClaude },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(f launchFixture, _ string) string { return f.project },
			wantArgs:       []string{"--name", "X Y", "--permission-mode", "plan", "--", "run the tests"},
		},
		{
			name:           "a session name with shell syntax, an inner dash and non-ASCII text stays literal",
			args:           []string{"--account-id", "claude-2", "--name", "修正 api-v2 \"$HOME\" $(id); *"},
			wantCommand:    "claude",
			wantClaudeHome: func(f launchFixture) string { return f.customClaude },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(f launchFixture, _ string) string { return f.project },
			wantArgs:       []string{"--name", "修正 api-v2 \"$HOME\" $(id); *"},
		},
		{
			name:           "codex with sandbox and approval policy and an inline prompt",
			args:           []string{"--account-id", "codex-1", "--cwd", "{other}", "--sandbox", "workspace-write", "--ask-for-approval", "on-request", "--prompt", "run the tests"},
			wantCommand:    "codex",
			wantClaudeHome: func(launchFixture) string { return "/wrong" },
			wantCodexHome:  func(f launchFixture) string { return f.codexHome },
			wantDir:        func(_ launchFixture, other string) string { return other },
			wantArgs:       []string{"--sandbox", "workspace-write", "--ask-for-approval", "on-request", "--", "run the tests"},
		},
		{
			name:           "a prompt that looks like a resume flag stays a prompt",
			args:           []string{"--account-id", "claude-2", "--prompt", "--resume 1234"},
			wantCommand:    "claude",
			wantClaudeHome: func(f launchFixture) string { return f.customClaude },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(f launchFixture, _ string) string { return f.project },
			wantArgs:       []string{"--", "--resume 1234"},
		},
		{
			name:           "an archived account stays usable",
			args:           []string{"--account-id", "claude-3", "--permission-mode", "acceptEdits"},
			wantCommand:    "claude",
			wantClaudeHome: func(f launchFixture) string { return f.archivedHome },
			wantCodexHome:  func(launchFixture) string { return "/wrong" },
			wantDir:        func(f launchFixture, _ string) string { return f.project },
			wantArgs:       []string{"--permission-mode", "acceptEdits"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			other := filepath.Join(filepath.Dir(f.project), "other")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			promptFile := filepath.Join(filepath.Dir(f.project), "prompt.txt")
			if err := os.WriteFile(promptFile, []byte(multiLinePrompt+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			registryBefore, err := os.ReadFile(f.registryPath)
			if err != nil {
				t.Fatal(err)
			}
			replacer := strings.NewReplacer("{project}", f.project, "{other}", other, "{promptFile}", promptFile)
			args := []string{}
			for _, arg := range tt.args {
				args = append(args, replacer.Replace(arg))
			}

			out, exitCode := f.run(t, binary, f.fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), args...)

			if exitCode != 0 {
				t.Fatalf("want exit 0, got %d\n%s", exitCode, out)
			}
			if got := f.recorded(t, "command"); got != tt.wantCommand {
				t.Errorf("launched %q, want %q", got, tt.wantCommand)
			}
			if got, want := f.recorded(t, "claude-home"), tt.wantClaudeHome(f); got != want {
				t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", got, want)
			}
			if got, want := f.recorded(t, "codex-home"), tt.wantCodexHome(f); got != want {
				t.Errorf("CODEX_HOME = %q, want %q", got, want)
			}
			if got, want := f.recorded(t, "pwd"), tt.wantDir(f, other); got != want {
				t.Errorf("working directory = %q, want %q", got, want)
			}
			if got := f.recordedArgs(t); !reflect.DeepEqual(got, tt.wantArgs) {
				t.Errorf("provider argv = %q, want %q", got, tt.wantArgs)
			}
			for _, dir := range []string{f.project, other, f.customClaude, f.archivedHome, f.codexHome, filepath.Join(f.home, ".claude")} {
				if names := dirNames(t, dir); len(names) != 0 {
					t.Errorf("launch wrote into %s: %v", dir, names)
				}
			}
			if names := dirNames(t, filepath.Dir(f.registryPath)); !reflect.DeepEqual(names, []string{"accounts.json"}) {
				t.Errorf("config dir = %v, want only accounts.json", names)
			}
			registryAfter, err := os.ReadFile(f.registryPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(registryAfter) != string(registryBefore) {
				t.Errorf("registry was rewritten:\n%s", registryAfter)
			}
		})
	}
}

func TestLaunchFailsBeforeStartingTheProvider(t *testing.T) {
	binary := buildAch(t)

	tests := []struct {
		name string
		// args may use {project}; setup may change the fixture first.
		args         []string
		setup        func(*testing.T, launchFixture)
		minimalPath  bool
		wantExitCode int
		wantStderr   string
	}{
		{
			name:         "no account id",
			args:         []string{"--cwd", "{project}"},
			wantExitCode: 2,
			wantStderr:   "usage: ach launch --account-id",
		},
		{
			name:         "an unexpected positional argument",
			args:         []string{"--account-id", "claude-2", "resume"},
			wantExitCode: 2,
			wantStderr:   "usage: ach launch --account-id",
		},
		{
			name:         "an unregistered account id",
			args:         []string{"--account-id", "claude-9"},
			wantExitCode: 1,
			wantStderr:   "account is not registered: claude-9",
		},
		{
			name: "an account that is not logged in",
			args: []string{"--account-id", "claude-2"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(f.record, "unauthenticated"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "account is not authenticated: claude-2",
		},
		{
			name:         "a working directory that does not exist",
			args:         []string{"--account-id", "claude-2", "--cwd", "{project}/gone"},
			wantExitCode: 1,
			wantStderr:   "working directory is unavailable",
		},
		{
			name: "a working directory that is a file",
			args: []string{"--account-id", "claude-2", "--cwd", "{project}/../a-file"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.project), "a-file"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "working directory is not a directory",
		},
		{
			name: "a provider CLI that is not installed",
			args: []string{"--account-id", "codex-1"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.Remove(filepath.Join(f.fakeBin, "codex")); err != nil {
					t.Fatal(err)
				}
			},
			minimalPath:  true,
			wantExitCode: 1,
			wantStderr:   "codex CLI is not installed",
		},
		{
			name:         "a codex option on a claude account",
			args:         []string{"--account-id", "claude-2", "--sandbox", "read-only"},
			wantExitCode: 2,
			wantStderr:   "--sandbox applies only to Codex accounts; claude-2 is a Claude account",
		},
		{
			name:         "a claude option on a codex account",
			args:         []string{"--account-id", "codex-1", "--permission-mode", "plan"},
			wantExitCode: 2,
			wantStderr:   "--permission-mode applies only to Claude accounts; codex-1 is a Codex account",
		},
		{
			name:         "a session name on a codex account",
			args:         []string{"--account-id", "codex-1", "--name", "X Y"},
			wantExitCode: 2,
			wantStderr:   "--name applies only to Claude accounts; codex-1 is a Codex account",
		},
		{
			name:         "a session name that reads as an option",
			args:         []string{"--account-id", "claude-2", "--name", "--resume"},
			wantExitCode: 2,
			wantStderr:   `--name must not start with "-"; got "--resume"`,
		},
		{
			name:         "a session name with a line break",
			args:         []string{"--account-id", "claude-2", "--name", "X\nY"},
			wantExitCode: 2,
			wantStderr:   "--name must not contain a control character or line break",
		},
		{
			name:         "a session name with a terminal escape",
			args:         []string{"--account-id", "claude-2", "--name", "X\x1b]0;Y\a"},
			wantExitCode: 2,
			wantStderr:   "--name must not contain a control character or line break",
		},
		{
			name:         "a permission mode outside the allowlist",
			args:         []string{"--account-id", "claude-2", "--permission-mode", "bypassPermissions"},
			wantExitCode: 2,
			wantStderr:   `--permission-mode must be one of acceptEdits, auto, dontAsk, manual, plan; got "bypassPermissions"`,
		},
		{
			name:         "a sandbox mode outside the allowlist",
			args:         []string{"--account-id", "codex-1", "--sandbox", "danger-full-access"},
			wantExitCode: 2,
			wantStderr:   `--sandbox must be one of read-only, workspace-write; got "danger-full-access"`,
		},
		{
			name:         "an option value that tries to smuggle a flag",
			args:         []string{"--account-id", "claude-2", "--permission-mode", "plan --resume"},
			wantExitCode: 2,
			wantStderr:   "--permission-mode must be one of",
		},
		{
			name:         "both prompt forms at once",
			args:         []string{"--account-id", "claude-2", "--prompt", "a", "--prompt-file", "{project}/../prompt.txt"},
			wantExitCode: 2,
			wantStderr:   "--prompt and --prompt-file cannot be used together",
		},
		{
			name:         "a prompt file that does not exist",
			args:         []string{"--account-id", "claude-2", "--prompt-file", "{project}/../missing.txt"},
			wantExitCode: 1,
			wantStderr:   "prompt file is unreadable",
		},
		{
			name: "an empty prompt file",
			args: []string{"--account-id", "claude-2", "--prompt-file", "{project}/../prompt.txt"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.project), "prompt.txt"), []byte("\n\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "prompt file is empty",
		},
		{
			name: "a prompt file too large for an argument",
			args: []string{"--account-id", "claude-2", "--prompt-file", "{project}/../prompt.txt"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.project), "prompt.txt"), []byte(strings.Repeat("x", 64*1024+1)), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "prompt is larger than 65536 bytes",
		},
		{
			name:         "an inline prompt over the limit",
			args:         []string{"--account-id", "claude-2", "--prompt", strings.Repeat("x", 64*1024+1)},
			wantExitCode: 1,
			wantStderr:   "prompt is larger than 65536 bytes",
		},
		{
			name:         "an empty prompt file path, as an unset variable leaves it",
			args:         []string{"--account-id", "claude-2", "--prompt-file", ""},
			wantExitCode: 2,
			wantStderr:   "invalid launch call: --prompt-file was given an empty value",
		},
		{
			name:         "an empty inline prompt",
			args:         []string{"--account-id", "claude-2", "--prompt", ""},
			wantExitCode: 2,
			wantStderr:   "invalid launch call: --prompt was given an empty value",
		},
		{
			name:         "an empty permission mode",
			args:         []string{"--account-id", "claude-2", "--permission-mode", ""},
			wantExitCode: 2,
			wantStderr:   "invalid launch call: --permission-mode was given an empty value",
		},
		{
			name:         "an empty session name",
			args:         []string{"--account-id", "claude-2", "--name", ""},
			wantExitCode: 2,
			wantStderr:   "invalid launch call: --name was given an empty value",
		},
		{
			name:         "an empty sandbox mode",
			args:         []string{"--account-id", "codex-1", "--sandbox", ""},
			wantExitCode: 2,
			wantStderr:   "invalid launch call: --sandbox was given an empty value",
		},
		{
			name: "a prompt file over the limit that is mostly whitespace",
			args: []string{"--account-id", "claude-2", "--prompt-file", "{project}/../prompt.txt"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.project), "prompt.txt"), []byte("short prompt"+strings.Repeat(" \n", 40*1024)), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "prompt is larger than 65536 bytes",
		},
		{
			name: "a prompt file far over the limit",
			args: []string{"--account-id", "claude-2", "--prompt-file", "{project}/../prompt.txt"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(filepath.Join(filepath.Dir(f.project), "prompt.txt"), []byte(strings.Repeat("x", 8*1024*1024)), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "prompt is larger than 65536 bytes",
		},
		{
			name: "a missing registry",
			args: []string{"--account-id", "claude-2"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.Remove(f.registryPath); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "account registry does not exist",
		},
		{
			name: "a corrupt registry is left alone",
			args: []string{"--account-id", "claude-2"},
			setup: func(t *testing.T, f launchFixture) {
				if err := os.WriteFile(f.registryPath, []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantExitCode: 1,
			wantStderr:   "account registry is invalid JSON",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			var registryBefore []byte
			if raw, err := os.ReadFile(f.registryPath); err == nil {
				registryBefore = raw
			}
			path := f.fakeBin + string(os.PathListSeparator) + os.Getenv("PATH")
			if tt.minimalPath {
				path = f.fakeBin + string(os.PathListSeparator) + "/usr/bin:/bin"
			}
			args := []string{}
			for _, arg := range tt.args {
				args = append(args, strings.ReplaceAll(arg, "{project}", f.project))
			}

			out, exitCode := f.run(t, binary, path, args...)

			if exitCode != tt.wantExitCode {
				t.Errorf("exit code = %d, want %d\n%s", exitCode, tt.wantExitCode, out)
			}
			if !strings.Contains(out, tt.wantStderr) {
				t.Errorf("output does not contain %q:\n%s", tt.wantStderr, out)
			}
			if _, err := os.Stat(filepath.Join(f.record, "launch")); !os.IsNotExist(err) {
				t.Errorf("the provider CLI was launched anyway (stat err: %v)", err)
			}
			if names := dirNames(t, f.project); len(names) != 0 {
				t.Errorf("launch wrote into the project: %v", names)
			}
			if registryBefore == nil {
				return
			}
			if names := dirNames(t, filepath.Dir(f.registryPath)); !reflect.DeepEqual(names, []string{"accounts.json"}) {
				t.Errorf("config dir = %v, want only accounts.json", names)
			}
			registryAfter, err := os.ReadFile(f.registryPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(registryAfter) != string(registryBefore) {
				t.Errorf("registry was rewritten:\n%s", registryAfter)
			}
		})
	}
}

// An API key in the caller's environment makes the real `claude auth status`
// report logged in on a home with no login, and outranks the home's login in
// a session. Neither may happen for a launch that names an account.
func TestLaunchKeepsAnInheritedAPIKeyOutOfTheLoginCheckAndTheSession(t *testing.T) {
	binary := buildAch(t)

	t.Run("the account's own login is what the check reads", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.callerEnv = []string{"ANTHROPIC_API_KEY=fake-key-for-test"}
		if err := os.WriteFile(filepath.Join(f.record, "unauthenticated"), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		out, exitCode := f.run(t, binary, f.fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "--account-id", "claude-2")

		if exitCode != 1 || !strings.Contains(out, "account is not authenticated: claude-2") {
			t.Errorf("want exit 1 and a not-authenticated error, got %d\n%s", exitCode, out)
		}
		if _, err := os.Stat(filepath.Join(f.record, "launch")); !os.IsNotExist(err) {
			t.Errorf("the provider CLI was launched anyway (stat err: %v)", err)
		}
	})

	t.Run("the session starts without the key", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.callerEnv = []string{"ANTHROPIC_API_KEY=fake-key-for-test"}

		out, exitCode := f.run(t, binary, f.fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "--account-id", "claude-2")

		if exitCode != 0 {
			t.Fatalf("want exit 0, got %d\n%s", exitCode, out)
		}
		if got := f.recorded(t, "api-key"); got != "<unset>" {
			t.Errorf("ANTHROPIC_API_KEY reached the provider CLI")
		}
		if got := f.recorded(t, "claude-home"); got != f.customClaude {
			t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", got, f.customClaude)
		}
		if !strings.Contains(out, "ach: ignoring ANTHROPIC_API_KEY for this launch; claude-2 uses the login stored in its own home") {
			t.Errorf("the dropped variable is not named:\n%s", out)
		}
		if strings.Contains(out, "fake-key-for-test") {
			t.Errorf("the output shows the key value:\n%s", out)
		}
	})
}

// endlessPrompt hands out bytes forever, as /dev/zero would, and fails the
// read once far more than the limit was taken so a missing bound cannot hang
// the test.
type endlessPrompt struct{ taken int }

func (p *endlessPrompt) Read(buf []byte) (int, error) {
	if p.taken > 4*maxPromptBytes {
		return 0, io.ErrNoProgress
	}
	for i := range buf {
		buf[i] = 'x'
	}
	p.taken += len(buf)
	return len(buf), nil
}

func TestReadPromptBytesStopsOneByteAfterTheLimit(t *testing.T) {
	source := &endlessPrompt{}

	_, err := readPromptBytes(source)

	if !errors.Is(err, errPromptTooLarge) {
		t.Errorf("err = %v, want the too-large error", err)
	}
	if source.taken > maxPromptBytes+1 {
		t.Errorf("took %d bytes from the source, want at most %d", source.taken, maxPromptBytes+1)
	}
}
