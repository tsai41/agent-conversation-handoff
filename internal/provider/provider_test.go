package provider

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tsai41/agent-conversation-handoff/internal/registry"
)

func TestSetEnvOverwritesExistingKeyEvenWhenValueIsEmpty(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR=", "PATH=/bin"}
	got := setEnv(env, "CLAUDE_CONFIG_DIR", "/home/x/.claude-2")
	want := []string{"CLAUDE_CONFIG_DIR=/home/x/.claude-2", "PATH=/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSetEnvAppendsWhenKeyAbsent(t *testing.T) {
	env := []string{"PATH=/bin"}
	got := setEnv(env, "CODEX_HOME", "/home/x/.codex")
	want := []string{"PATH=/bin", "CODEX_HOME=/home/x/.codex"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRemoveEnvDropsEmptyValueEntryToo(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR=", "PATH=/bin"}
	got := removeEnv(env, "CLAUDE_CONFIG_DIR")
	want := []string{"PATH=/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSetEnvDoesNotMatchAKeyThatIsAPrefixOfAnother(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR_2=/other"}
	got := setEnv(env, "CLAUDE_CONFIG_DIR", "/home/x/.claude")
	want := []string{"CLAUDE_CONFIG_DIR_2=/other", "CLAUDE_CONFIG_DIR=/home/x/.claude"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLaunchBannerNamesProviderNumberAliasAndHome(t *testing.T) {
	got := launchBanner(registry.Account{ID: "claude-4", Provider: "claude", Number: 4, Alias: "work", Home: "/tmp/home-4"})
	want := "ach 啟動帳號：Claude #4 work（/tmp/home-4）"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLaunchBannerOmitsAnEmptyAlias(t *testing.T) {
	got := launchBanner(registry.Account{ID: "codex-1", Provider: "codex", Number: 1, Home: "/tmp/codex"})
	if strings.Contains(got, "  ") || !strings.Contains(got, "#1（") {
		t.Fatalf("expected no alias gap, got %q", got)
	}
}

func TestShellLaunchArgsInvokeTheConfiguredCommandThroughZsh(t *testing.T) {
	got := shellLaunchArgs("claude", "--resume", "session-id")
	if len(got) != 7 || !reflect.DeepEqual(got[:2], []string{"zsh", "-lic"}) ||
		!reflect.DeepEqual(got[3:], []string{"ach-launch", "claude", "--resume", "session-id"}) {
		t.Fatalf("unexpected argv shape: %q", got)
	}
}

func TestLaunchScriptRestoresTheAccountEnvironmentAfterStartup(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	work := t.TempDir()
	launch := t.TempDir()
	report := `print -r -- "pwd=$PWD"; print -r -- "claude=${CLAUDE_CONFIG_DIR-<unset>}"; print -r -- "codex=${CODEX_HOME-<unset>}"; env | grep '^ACH_LAUNCH' || true`
	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{
			name: "claude custom home",
			env:  []string{"ACH_LAUNCH_PROVIDER=claude", "ACH_LAUNCH_HOME=/accounts/two", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=0"},
			want: []string{"claude=/accounts/two"},
		},
		{
			name: "claude default home unsets the variable",
			env:  []string{"ACH_LAUNCH_PROVIDER=claude", "ACH_LAUNCH_HOME=/home/x/.claude", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=1"},
			want: []string{"claude=<unset>"},
		},
		{
			name: "codex home",
			env:  []string{"ACH_LAUNCH_PROVIDER=codex", "ACH_LAUNCH_HOME=/accounts/codex", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=0"},
			want: []string{"codex=/accounts/codex"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := shellLaunchArgs("zsh", "-f", "-c", report)
			cmd := exec.Command(zsh, append([]string{"-f", "-c"}, args[2:]...)...)
			cmd.Env = append(os.Environ(), tt.env...)
			cmd.Env = append(cmd.Env, "ACH_LAUNCH_CWD="+work, "CLAUDE_CONFIG_DIR=/wrong", "CODEX_HOME=/wrong")
			cmd.Dir = launch
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("launch script failed: %v\n%s", err, out)
			}
			for _, want := range append(tt.want, "pwd="+work) {
				if !strings.Contains(string(out), want+"\n") {
					t.Fatalf("expected %q in output:\n%s", want, out)
				}
			}
			if strings.Contains(string(out), "ACH_LAUNCH") {
				t.Fatalf("ACH_LAUNCH vars leaked:\n%s", out)
			}
		})
	}
}

func TestLaunchScriptSurvivesStartupFilesThatChangeDirectoryAndEnvironment(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed")
	}
	zdotdir := t.TempDir()
	rc := "export CLAUDE_CONFIG_DIR=/wrong\nexport CODEX_HOME=/wrong\ncd /\n"
	for _, name := range []string{".zprofile", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(zdotdir, name), []byte(rc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	work := t.TempDir()
	report := `print -r -- "pwd=$PWD"; print -r -- "claude=${CLAUDE_CONFIG_DIR-<unset>}"; print -r -- "codex=${CODEX_HOME-<unset>}"`
	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{
			name: "claude custom home",
			env:  []string{"ACH_LAUNCH_PROVIDER=claude", "ACH_LAUNCH_HOME=/accounts/two", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=0"},
			want: []string{"claude=/accounts/two"},
		},
		{
			name: "claude default home unsets the variable",
			env:  []string{"ACH_LAUNCH_PROVIDER=claude", "ACH_LAUNCH_HOME=/home/x/.claude", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=1"},
			want: []string{"claude=<unset>"},
		},
		{
			name: "codex home",
			env:  []string{"ACH_LAUNCH_PROVIDER=codex", "ACH_LAUNCH_HOME=/accounts/codex", "ACH_LAUNCH_DEFAULT_CLAUDE_HOME=0"},
			want: []string{"codex=/accounts/codex"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := shellLaunchArgs("zsh", "-f", "-c", report)
			cmd := exec.Command(zsh, args[1:]...)
			cmd.Env = append(os.Environ(), tt.env...)
			cmd.Env = append(cmd.Env, "ZDOTDIR="+zdotdir, "ACH_LAUNCH_CWD="+work)
			cmd.Dir = t.TempDir()
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("launch script failed: %v\n%s", err, out)
			}
			for _, want := range append(tt.want, "pwd="+work) {
				if !strings.Contains(string(out), want+"\n") {
					t.Fatalf("expected %q in output:\n%s", want, out)
				}
			}
		})
	}
}

func TestLaunchDirFallsBackToTheCurrentDirectory(t *testing.T) {
	existing := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		dir  string
		want string
	}{
		{name: "existing directory", dir: existing, want: existing},
		{name: "empty", dir: "", want: cwd},
		{name: "missing", dir: filepath.Join(existing, "gone"), want: cwd},
		{name: "a file", dir: os.Args[0], want: cwd},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := launchDir(tt.dir)
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// identityProbeScript stands in for claude and codex. Started as a session it
// records where it ran and what identity it was given. For the status
// subcommands it reports logged in only when an inherited credential is
// present, the way the real claude does on a home with no login.
func identityProbeScript(record string) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
record=%q
if [ "$1 $2" = 'auth status' ]; then
  [ -n "$ANTHROPIC_API_KEY" ] && exit 0
  exit 1
fi
if [ "$1 $2" = 'login status' ]; then
  [ -n "$CODEX_ACCESS_TOKEN" ] && exit 0
  exit 1
fi
{
  printf 'pwd=%%s\n' "$(pwd -P)"
  printf 'args=%%s\n' "$*"
  for name in CLAUDE_CONFIG_DIR CODEX_HOME ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_BASE_URL OPENAI_API_KEY CODEX_ACCESS_TOKEN CODEX_API_KEY; do
    if [ -n "${!name+set}" ]; then printf '%%s=%%s\n' "$name" "${!name}"; else printf '%%s=<unset>\n' "$name"; fi
  done
  env | grep '^ACH_LAUNCH' || true
} > "$record/launched"
`, record)
}

// TestHelperLaunchNew is the child half of runLaunchNew: LaunchNew replaces
// the process, so it cannot run inside the test itself.
func TestHelperLaunchNew(t *testing.T) {
	if os.Getenv("ACH_TEST_LAUNCH_NEW") != "1" {
		return
	}
	if dir := os.Getenv("ACH_TEST_REMOVE_AFTER_CHECK"); dir != "" {
		afterNewSessionCheck = func() { os.RemoveAll(dir) }
	}
	account := registry.Account{ID: os.Getenv("ACH_TEST_PROVIDER") + "-1", Provider: os.Getenv("ACH_TEST_PROVIDER"), Number: 1, Home: os.Getenv("ACH_TEST_ACCOUNT_HOME")}
	err := LaunchNew(account, NewSession{Dir: os.Getenv("ACH_TEST_DIR")})
	fmt.Fprintln(os.Stderr, "LaunchNew returned:", err)
	os.Exit(3)
}

type launchNewCase struct {
	provider string
	// defaultHome launches the account whose home is $HOME/.claude.
	defaultHome bool
	// zshrc may use {wrong} for a directory that is not the account home.
	zshrc            string
	callerEnv        []string
	removeAfterCheck bool
	// wrapperScript replaces the claude on PATH with this script; the
	// recording fake stays reachable as claude-real.
	wrapperScript string
}

type launchNewResult struct {
	accountHome string
	dir         string
	startedFrom string
	stderr      string
	exitCode    int
	// launched is nil when the provider CLI never ran.
	launched map[string]string
}

func runLaunchNew(t *testing.T, tc launchNewCase) launchNewResult {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	fakeBin := filepath.Join(root, "bin")
	zdotdir := filepath.Join(root, "zdotdir")
	record := filepath.Join(root, "record")
	result := launchNewResult{
		accountHome: filepath.Join(home, ".account-2"),
		dir:         filepath.Join(root, "project"),
		startedFrom: filepath.Join(root, "started-from"),
	}
	if tc.defaultHome {
		result.accountHome = filepath.Join(home, ".claude")
	}
	for _, dir := range []string{fakeBin, zdotdir, record, result.accountHome, result.dir, result.startedFrom} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(identityProbeScript(record)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if tc.wrapperScript != "" {
		if err := os.Rename(filepath.Join(fakeBin, "claude"), filepath.Join(fakeBin, "claude-real")); err != nil {
			t.Fatal(err)
		}
		wrapper := strings.ReplaceAll(tc.wrapperScript, "{wrong}", filepath.Join(root, "wrong"))
		if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	zshrc := strings.ReplaceAll(tc.zshrc, "{wrong}", filepath.Join(root, "wrong"))
	if err := os.WriteFile(filepath.Join(zdotdir, ".zshrc"), []byte(zshrc), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperLaunchNew$")
	cmd.Dir = result.startedFrom
	cmd.Env = append(os.Environ(),
		"ACH_TEST_LAUNCH_NEW=1",
		"ACH_TEST_PROVIDER="+tc.provider,
		"ACH_TEST_ACCOUNT_HOME="+result.accountHome,
		"ACH_TEST_DIR="+result.dir,
		"HOME="+home,
		"ZDOTDIR="+zdotdir,
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	if tc.removeAfterCheck {
		cmd.Env = append(cmd.Env, "ACH_TEST_REMOVE_AFTER_CHECK="+result.dir)
	}
	cmd.Env = append(cmd.Env, tc.callerEnv...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exitErr):
		result.exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("could not run the helper: %v", runErr)
	}
	result.stderr = stderr.String()

	raw, err := os.ReadFile(filepath.Join(record, "launched"))
	if os.IsNotExist(err) {
		return result
	}
	if err != nil {
		t.Fatal(err)
	}
	result.launched = map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		name, value, _ := strings.Cut(line, "=")
		result.launched[name] = value
	}
	return result
}

func TestLaunchNewStartsOnTheNamedAccountWhateverTheEnvironmentSays(t *testing.T) {
	tests := []struct {
		name       string
		tc         launchNewCase
		homeVar    string
		wantUnset  bool
		wantArgs   string
		wantStderr []string
	}{
		{
			name: "credentials inherited from the caller",
			tc: launchNewCase{
				provider: "claude",
				callerEnv: []string{
					"CLAUDE_CONFIG_DIR=/caller-home", "ANTHROPIC_API_KEY=fake-key-for-test", "ANTHROPIC_AUTH_TOKEN=fake-token-for-test",
					"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_OAUTH_TOKEN=fake-oauth-for-test", "ANTHROPIC_BASE_URL=https://fake.invalid",
				},
			},
			homeVar:    "CLAUDE_CONFIG_DIR",
			wantStderr: []string{"ach: ignoring CLAUDE_CODE_USE_BEDROCK, ANTHROPIC_AUTH_TOKEN, ANTHROPIC_API_KEY, CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_BASE_URL for this launch; claude-1 uses the login stored in its own home"},
		},
		{
			name: "a startup file that switches account and exports a key",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "export CLAUDE_CONFIG_DIR={wrong}\nexport ANTHROPIC_API_KEY=fake-key-from-startup\ncd /\n",
			},
			homeVar:    "CLAUDE_CONFIG_DIR",
			wantStderr: []string{"ach: ignoring ANTHROPIC_API_KEY set by a shell startup file"},
		},
		{
			name: "the default claude home with a startup file that names another",
			tc: launchNewCase{
				provider:    "claude",
				defaultHome: true,
				zshrc:       "export CLAUDE_CONFIG_DIR={wrong}\n",
				callerEnv:   []string{"CLAUDE_CONFIG_DIR=/caller-home"},
			},
			homeVar:   "CLAUDE_CONFIG_DIR",
			wantUnset: true,
		},
		{
			name: "codex with an inherited key and a startup file that switches account",
			tc: launchNewCase{
				provider:  "codex",
				zshrc:     "export CODEX_HOME={wrong}\nexport CODEX_ACCESS_TOKEN=fake-token-from-startup\n",
				callerEnv: []string{"OPENAI_API_KEY=fake-key-for-test", "CODEX_API_KEY=fake-key-for-test"},
			},
			homeVar: "CODEX_HOME",
			wantStderr: []string{
				"ach: ignoring CODEX_API_KEY, OPENAI_API_KEY for this launch; codex-1 uses the login stored in its own home",
				"ach: ignoring CODEX_ACCESS_TOKEN set by a shell startup file",
			},
		},
		{
			name: "an alias for the provider command is not applied",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "alias claude='CLAUDE_CONFIG_DIR={wrong} ANTHROPIC_API_KEY=fake-key-from-alias claude --from-alias'\n",
			},
			homeVar: "CLAUDE_CONFIG_DIR",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runLaunchNew(t, tt.tc)

			if got.exitCode != 0 || got.launched == nil {
				t.Fatalf("the provider CLI was not launched (exit %d):\n%s", got.exitCode, got.stderr)
			}
			wantHome := got.accountHome
			if tt.wantUnset {
				wantHome = "<unset>"
			}
			if home := got.launched[tt.homeVar]; home != wantHome {
				t.Errorf("%s = %q, want %q", tt.homeVar, home, wantHome)
			}
			if got.launched["pwd"] != got.dir {
				t.Errorf("working directory = %q, want %q", got.launched["pwd"], got.dir)
			}
			if got.launched["args"] != tt.wantArgs {
				t.Errorf("provider args = %q, want %q", got.launched["args"], tt.wantArgs)
			}
			for _, name := range identityEnv(registry.Account{Provider: tt.tc.provider}) {
				if value, recorded := got.launched[name]; recorded && value != "<unset>" {
					t.Errorf("%s reached the provider CLI", name)
				}
			}
			for name := range got.launched {
				if strings.HasPrefix(name, "ACH_LAUNCH") {
					t.Errorf("%s leaked into the provider CLI", name)
				}
			}
			for _, want := range tt.wantStderr {
				if !strings.Contains(got.stderr, want) {
					t.Errorf("stderr does not contain %q:\n%s", want, got.stderr)
				}
			}
			if strings.Contains(got.stderr, "fake-") {
				t.Errorf("stderr shows a credential value:\n%s", got.stderr)
			}
		})
	}
}

func TestLaunchNewStopsWhenTheTargetCannotBeConfirmed(t *testing.T) {
	const claudeFunction = "ach: claude is a shell function here, so the target account cannot be confirmed; nothing was started"
	const codexFunction = "ach: codex is a shell function here, so the target account cannot be confirmed; nothing was started"
	tests := []struct {
		name       string
		tc         launchNewCase
		wantStderr string
	}{
		{
			name: "a wrapper function that picks its own account home",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "claude() { CLAUDE_CONFIG_DIR={wrong} command claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a wrapper function that passes a key through env",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "claude() { env ANTHROPIC_API_KEY=fake-key-from-wrapper claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a codex wrapper function that picks its own home",
			tc: launchNewCase{
				provider: "codex",
				zshrc:    "codex() { CODEX_HOME={wrong} command codex \"$@\" }\n",
			},
			wantStderr: codexFunction,
		},
		{
			name: "a wrapper whose helper function switches the account home",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "pick_account() { export CLAUDE_CONFIG_DIR={wrong} }\nclaude() { pick_account && command claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "the default home with a wrapper whose helper function names another home",
			tc: launchNewCase{
				provider:    "claude",
				defaultHome: true,
				zshrc:       "pick_account() { export CLAUDE_CONFIG_DIR={wrong} }\nclaude() { pick_account; command claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a wrapper whose helper function shadows the locked account home",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "run_as_other() { local -x CLAUDE_CONFIG_DIR={wrong}; command claude \"$@\" }\nclaude() { run_as_other \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a wrapper whose helper function exports a key again",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "load_key() { export ANTHROPIC_API_KEY=fake-key-from-helper }\nclaude() { load_key; command claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "the default home with a wrapper whose helper function exports a key again",
			tc: launchNewCase{
				provider:    "claude",
				defaultHome: true,
				zshrc:       "load_key() { export ANTHROPIC_API_KEY=fake-key-from-helper }\nclaude() { load_key; command claude \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a codex wrapper whose helper function exports a token again",
			tc: launchNewCase{
				provider: "codex",
				zshrc:    "load_token() { export CODEX_ACCESS_TOKEN=fake-token-from-helper }\ncodex() { load_token; command codex \"$@\" }\n",
			},
			wantStderr: codexFunction,
		},
		{
			name: "a wrapper function that leaves the identity alone",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "claude() { command claude --add-dir /extra \"$@\" }\n",
			},
			wantStderr: claudeFunction,
		},
		{
			name: "a startup file that locks another account home",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "typeset -rx CLAUDE_CONFIG_DIR={wrong}\n",
			},
			wantStderr: "CLAUDE_CONFIG_DIR",
		},
		{
			name: "the default home with a startup file that locks another account home",
			tc: launchNewCase{
				provider:    "claude",
				defaultHome: true,
				zshrc:       "typeset -rx CLAUDE_CONFIG_DIR={wrong}\n",
			},
			wantStderr: "CLAUDE_CONFIG_DIR",
		},
		{
			name: "a startup file that locks a key",
			tc: launchNewCase{
				provider: "claude",
				zshrc:    "typeset -rx ANTHROPIC_API_KEY=fake-key-from-startup\n",
			},
			wantStderr: "ANTHROPIC_API_KEY",
		},
		{
			name:       "a working directory removed after the checks passed",
			tc:         launchNewCase{provider: "claude", removeAfterCheck: true},
			wantStderr: "ach: working directory is gone: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runLaunchNew(t, tt.tc)

			if got.launched != nil {
				t.Errorf("the provider CLI was launched anyway: %v", got.launched)
			}
			if got.exitCode == 0 {
				t.Errorf("want a non-zero exit, got 0")
			}
			if !strings.Contains(got.stderr, tt.wantStderr) {
				t.Errorf("stderr does not contain %q:\n%s", tt.wantStderr, got.stderr)
			}
			if strings.Contains(got.stderr, "fake-") {
				t.Errorf("stderr shows a credential value:\n%s", got.stderr)
			}
		})
	}
}

// This pins a limit, not a guarantee: ach hands the right environment to
// whatever "claude" is on PATH and cannot see what a wrapper script does next.
func TestLaunchNewCannotSeeInsideAWrapperScriptOnPath(t *testing.T) {
	got := runLaunchNew(t, launchNewCase{
		provider:      "claude",
		wrapperScript: "#!/usr/bin/env bash\nCLAUDE_CONFIG_DIR={wrong} ANTHROPIC_API_KEY=fake-key-from-script exec claude-real \"$@\"\n",
	})

	if got.exitCode != 0 || got.launched == nil {
		t.Fatalf("the wrapper script was not run (exit %d):\n%s", got.exitCode, got.stderr)
	}
	if got.launched["CLAUDE_CONFIG_DIR"] == got.accountHome || got.launched["ANTHROPIC_API_KEY"] == "<unset>" {
		t.Errorf("the wrapper script's changes did not reach the provider CLI, so the documented limit is out of date: %v", got.launched)
	}
}

func TestResumeDirectoryStillFallsBackWhereANewSessionDirectoryDoesNot(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	resumeDir, err := launchDir(gone)
	if err != nil || resumeDir != cwd {
		t.Errorf("launchDir = %q, %v; want the current directory %q", resumeDir, err, cwd)
	}
	if newDir, err := newSessionDir(gone); err == nil {
		t.Errorf("newSessionDir = %q, want an error", newDir)
	}
}

func TestNewSessionAuthStatusIgnoresInheritedCredentials(t *testing.T) {
	home := t.TempDir()
	fakeBin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(identityProbeScript(home)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTHROPIC_API_KEY", "fake-key-for-test")
	t.Setenv("CODEX_ACCESS_TOKEN", "fake-token-for-test")

	tests := []struct {
		name    string
		account registry.Account
	}{
		{"claude", registry.Account{ID: "claude-2", Provider: "claude", Number: 2, Home: filepath.Join(home, ".claude-2")}},
		{"codex", registry.Account{ID: "codex-1", Provider: "codex", Number: 1, Home: filepath.Join(home, ".codex")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inherited, err := AuthStatus(tt.account)
			if err != nil || !inherited {
				t.Fatalf("AuthStatus = %v, %v; the existing check keeps the caller's environment", inherited, err)
			}
			authenticated, err := NewSessionAuthStatus(tt.account)
			if err != nil || authenticated {
				t.Errorf("NewSessionAuthStatus = %v, %v; an inherited credential is not the account's login", authenticated, err)
			}
		})
	}
}
