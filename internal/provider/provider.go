// Package provider execs into the claude/codex CLIs with the right
// per-account environment (CLAUDE_CONFIG_DIR / CODEX_HOME).
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/tsai41/agent-conversation-handoff/internal/registry"
)

// isDefaultClaudeHome reports whether home is the user's default ~/.claude,
// which Claude reads without CLAUDE_CONFIG_DIR.
func isDefaultClaudeHome(home string) (bool, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	defaultHome, err := filepath.Abs(filepath.Join(userHome, ".claude"))
	if err != nil {
		return false, err
	}
	return home == defaultHome, nil
}

func environment(account registry.Account) ([]string, error) {
	env := os.Environ()
	home, err := filepath.Abs(account.Home)
	if err != nil {
		return nil, err
	}
	if account.Provider == "claude" {
		isDefault, err := isDefaultClaudeHome(home)
		if err != nil {
			return nil, err
		}
		if isDefault {
			env = removeEnv(env, "CLAUDE_CONFIG_DIR")
		} else {
			env = setEnv(env, "CLAUDE_CONFIG_DIR", home)
		}
		return env, nil
	}
	return setEnv(env, "CODEX_HOME", home), nil
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func removeEnv(env []string, key string) []string {
	prefix := key + "="
	result := env[:0]
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func command(account registry.Account) string {
	if account.Provider == "claude" {
		return "claude"
	}
	return "codex"
}

// shellLaunchArgs invokes the provider command through the user's login zsh.
// This preserves project-specific shell functions such as wrappers that add
// repository context before calling the real provider CLI. The selected
// account environment is restored after shell startup files have run, since
// they may change it.
func shellLaunchArgs(providerCommand string, args ...string) []string {
	const launchScript = `builtin cd -- "$ACH_LAUNCH_CWD" || builtin exit
if [[ "$ACH_LAUNCH_PROVIDER" == "claude" ]]; then
  if [[ "$ACH_LAUNCH_DEFAULT_CLAUDE_HOME" == "1" ]]; then
    builtin unset CLAUDE_CONFIG_DIR
  else
    builtin export CLAUDE_CONFIG_DIR="$ACH_LAUNCH_HOME"
  fi
else
  builtin export CODEX_HOME="$ACH_LAUNCH_HOME"
fi
builtin unset ACH_LAUNCH_CWD ACH_LAUNCH_PROVIDER ACH_LAUNCH_HOME ACH_LAUNCH_DEFAULT_CLAUDE_HOME
"$@"`
	return append([]string{"zsh", "-lic", launchScript, "ach-launch", providerCommand}, args...)
}

func launchDir(dir string) (string, error) {
	if dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return filepath.Abs(dir)
		}
		fmt.Fprintf(os.Stderr, "recorded directory %s is gone; resuming from current directory\n", dir)
	}
	return currentDir()
}

func currentDir() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("current directory unavailable: %w", err)
	}
	return cwd, nil
}

func launchThroughShell(account registry.Account, cwd string, args ...string) error {
	env, err := environment(account)
	if err != nil {
		return err
	}
	return execLaunchScript(account, env, cwd, shellLaunchArgs(command(account), args...))
}

// execLaunchScript replaces the current process with a login zsh running
// shellArgs. cwd is final: the script stops if it cannot enter it.
func execLaunchScript(account registry.Account, env []string, cwd string, shellArgs []string) error {
	home, err := filepath.Abs(account.Home)
	if err != nil {
		return err
	}
	defaultClaudeHome := "0"
	if account.Provider == "claude" {
		isDefault, err := isDefaultClaudeHome(home)
		if err != nil {
			return err
		}
		if isDefault {
			defaultClaudeHome = "1"
		}
	}
	env = setEnv(env, "ACH_LAUNCH_CWD", cwd)
	env = setEnv(env, "ACH_LAUNCH_PROVIDER", account.Provider)
	env = setEnv(env, "ACH_LAUNCH_HOME", home)
	env = setEnv(env, "ACH_LAUNCH_DEFAULT_CLAUDE_HOME", defaultClaudeHome)
	if _, err := exec.LookPath(command(account)); err != nil {
		return err
	}
	shell, err := exec.LookPath("zsh")
	if err != nil {
		return fmt.Errorf("zsh is required: %w", err)
	}
	fmt.Println(launchBanner(account))
	return syscall.Exec(shell, shellArgs, env)
}

// Launch replaces the current process with the provider CLI, passing prompt
// as its single argument (used to point a freshly-handed-off session at its
// transcript).
func Launch(account registry.Account, prompt string) error {
	cwd, err := currentDir()
	if err != nil {
		return err
	}
	// "--" keeps a wrapper's variadic options (claude --add-dir) from consuming the prompt.
	return launchThroughShell(account, cwd, "--", prompt)
}

// LaunchSession replaces the current process with the provider CLI, no
// arguments (used to just open the account's normal interactive session).
func LaunchSession(account registry.Account) error {
	cwd, err := currentDir()
	if err != nil {
		return err
	}
	return launchThroughShell(account, cwd)
}

// NewSession is a fresh conversation to start on an account. Name is the
// display name the provider CLI shows for it. The permission fields carry the
// provider CLI's own values for the flag of the same name.
type NewSession struct {
	Dir            string
	Prompt         string
	Name           string
	PermissionMode string
	Sandbox        string
	AskForApproval string
}

// ErrInvalidOption marks a NewSession option the account's provider does not
// have, or a value it does not accept.
var ErrInvalidOption = errors.New("invalid launch option")

// Values that switch every permission check off (bypassPermissions,
// danger-full-access) are left out on purpose.
var (
	claudePermissionModes = []string{"acceptEdits", "auto", "dontAsk", "manual", "plan"}
	codexSandboxModes     = []string{"read-only", "workspace-write"}
	codexApprovalPolicies = []string{"on-request", "never"}
)

// checkSessionName refuses a name that a wrapper could read as an option, or
// that could break out of the terminal title the provider CLI puts it in.
func checkSessionName(name string) error {
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf(`%w: --name must not start with "-"; got %q`, ErrInvalidOption, name)
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%w: --name must not contain a control character or line break; got %q", ErrInvalidOption, name)
	}
	return nil
}

func newSessionArgs(account registry.Account, session NewSession) ([]string, error) {
	options := []struct {
		flag     string
		provider string
		allowed  []string // nil for free text
		value    string
	}{
		{"--name", "claude", nil, session.Name},
		{"--permission-mode", "claude", claudePermissionModes, session.PermissionMode},
		{"--sandbox", "codex", codexSandboxModes, session.Sandbox},
		{"--ask-for-approval", "codex", codexApprovalPolicies, session.AskForApproval},
	}
	if err := checkSessionName(session.Name); err != nil {
		return nil, err
	}
	var args []string
	for _, option := range options {
		if option.value == "" {
			continue
		}
		if option.provider != account.Provider {
			return nil, fmt.Errorf("%w: %s applies only to %s accounts; %s is a %s account", ErrInvalidOption,
				option.flag, registry.ProviderNames[option.provider], account.ID, registry.ProviderNames[account.Provider])
		}
		if option.allowed != nil && !slices.Contains(option.allowed, option.value) {
			return nil, fmt.Errorf("%w: %s must be one of %s; got %q", ErrInvalidOption,
				option.flag, strings.Join(option.allowed, ", "), option.value)
		}
		args = append(args, option.flag, option.value)
	}
	if session.Prompt != "" {
		// "--" keeps a prompt that starts with "-" from being read as an option.
		args = append(args, "--", session.Prompt)
	}
	return args, nil
}

// Variables that make the provider CLI use a credential, provider or
// endpoint other than the login stored in the account home. Claude names
// are from its documented authentication precedence and environment
// variable list; the Codex ones are read by the installed CLI.
var (
	claudeIdentityEnv = []string{
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_MANTLE",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
		"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY",
		"CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR",
		"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN",
		"ANTHROPIC_PROFILE", "ANTHROPIC_CONFIG_DIR", "ANTHROPIC_FEDERATION_RULE_ID", "ANTHROPIC_ORGANIZATION_ID",
		"ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
	}
	codexIdentityEnv = []string{
		"CODEX_ACCESS_TOKEN", "CODEX_API_KEY", "OPENAI_API_KEY",
		"OPENAI_FEDERATION_RULE_ID", "OPENAI_IDENTITY_TOKEN_FILE",
	}
)

func identityEnv(account registry.Account) []string {
	if account.Provider == "claude" {
		return claudeIdentityEnv
	}
	return codexIdentityEnv
}

// newSessionEnvironment is environment without the inherited variables that
// would outrank the account home's own login. dropped names the ones removed.
func newSessionEnvironment(account registry.Account) (env []string, dropped []string, err error) {
	env, err = environment(account)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range identityEnv(account) {
		if _, inherited := os.LookupEnv(name); inherited {
			dropped = append(dropped, name)
			env = removeEnv(env, name)
		}
	}
	return env, dropped, nil
}

// newSessionShellArgs is shellLaunchArgs for a launch that must end up on the
// named account or not start. After the startup files it sets the account
// home and drops the identity variables again. It then stops if the provider
// command is a shell function: a function can call helpers, shadow a
// read-only name with "local -x" or go through env, so nothing set here
// holds once it runs. An external command runs with exactly this environment.
//
// A fatal error in a chpwd hook, such as one that calls itself without end,
// would abort the script with status 0; the always block turns it into a stop.
//
// The directory and HOME are checked last, after cd has run any chpwd hook.
// HOME matters to every Claude account: it locates the default account home,
// and macOS finds the login keychain that holds the other logins through it.
// Codex takes its home from CODEX_HOME alone.
//
// no_check_jobs comes first: with a terminal and a job left running by a
// startup file, zsh otherwise refuses the first exit and ends with status 0.
func newSessionShellArgs(providerCommand string, args ...string) []string {
	const launchScript = `builtin setopt no_check_jobs
ach_stop() {
  builtin print -u2 -r -- "ach: $1; nothing was started"
  builtin exit 1
}
{
  builtin cd -- "$ACH_LAUNCH_CWD" || ach_stop "working directory is gone: $ACH_LAUNCH_CWD"
} always {
  if (( TRY_BLOCK_ERROR )); then
    TRY_BLOCK_ERROR=0
    ach_stop "a chpwd hook failed while entering $ACH_LAUNCH_CWD"
  fi
}
ach_home_var=CODEX_HOME
if [[ "$ACH_LAUNCH_PROVIDER" == "claude" ]]; then
  ach_home_var=CLAUDE_CONFIG_DIR
fi
for ach_name in $ach_home_var ${(s: :)ACH_LAUNCH_IDENTITY_ENV}; do
  if [[ "${(tP)ach_name}" == *readonly* ]]; then
    ach_stop "a shell startup file made $ach_name read-only, so the target account cannot be confirmed"
  fi
done
if [[ "$ACH_LAUNCH_PROVIDER" == "claude" && "$ACH_LAUNCH_DEFAULT_CLAUDE_HOME" == "1" ]]; then
  builtin unset CLAUDE_CONFIG_DIR
else
  builtin export "$ach_home_var=$ACH_LAUNCH_HOME"
fi
for ach_name in ${(s: :)ACH_LAUNCH_IDENTITY_ENV}; do
  if [[ -v $ach_name ]]; then
    builtin print -u2 -r -- "ach: ignoring $ach_name set by a shell startup file"
    builtin unset $ach_name
  fi
done
if (( ${+functions[$1]} )); then
  ach_stop "$1 is a shell function here, so the target account cannot be confirmed"
fi
if [[ ! ( . -ef "$ACH_LAUNCH_CWD" && "${PWD-}" -ef . ) ]]; then
  ach_stop "a shell startup file or hook left the session in ${PWD-} instead of $ACH_LAUNCH_CWD"
fi
if [[ "$ACH_LAUNCH_PROVIDER" == "claude" && ! ( "${HOME-}" == /* && "${HOME-}" -ef "$ACH_LAUNCH_USER_HOME" && "${(t)HOME}" == *export* ) ]]; then
  ach_stop "HOME is missing or is not the directory ach checked, so the target account cannot be confirmed"
fi
builtin unset ACH_LAUNCH_CWD ACH_LAUNCH_PROVIDER ACH_LAUNCH_HOME ACH_LAUNCH_DEFAULT_CLAUDE_HOME ACH_LAUNCH_IDENTITY_ENV ACH_LAUNCH_USER_HOME ach_name ach_home_var
builtin unfunction ach_stop
"$@"`
	return append([]string{"zsh", "-lic", launchScript, "ach-launch", providerCommand}, args...)
}

// newSessionDir is strict where launchDir falls back: a caller that named a
// directory must not land somewhere else.
func newSessionDir(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("working directory is unavailable: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("working directory is not a directory: %s", dir)
	}
	return filepath.Abs(dir)
}

func prepareNewSession(account registry.Account, session NewSession) (dir string, args []string, err error) {
	args, err = newSessionArgs(account, session)
	if err != nil {
		return "", nil, err
	}
	dir, err = newSessionDir(session.Dir)
	if err != nil {
		return "", nil, err
	}
	if _, err := exec.LookPath(command(account)); err != nil {
		return "", nil, fmt.Errorf("%s CLI is not installed: %w", command(account), err)
	}
	return dir, args, nil
}

// afterNewSessionCheck lets a test change the world between the checks and
// the exec.
var afterNewSessionCheck func()

// CheckNewSession reports why session cannot start on account. It changes
// nothing and does not look at the account's login state.
func CheckNewSession(account registry.Account, session NewSession) error {
	_, _, err := prepareNewSession(account, session)
	return err
}

// LaunchNew replaces the current process with the provider CLI opening a
// fresh conversation for account in session.Dir.
func LaunchNew(account registry.Account, session NewSession) error {
	dir, args, err := prepareNewSession(account, session)
	if err != nil {
		return err
	}
	env, dropped, err := newSessionEnvironment(account)
	if err != nil {
		return err
	}
	if len(dropped) > 0 {
		fmt.Fprintf(os.Stderr, "ach: ignoring %s for this launch; %s uses the login stored in its own home\n", strings.Join(dropped, ", "), account.ID)
	}
	if account.Provider == "claude" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		userHome, err = filepath.Abs(userHome)
		if err != nil {
			return err
		}
		env = setEnv(env, "ACH_LAUNCH_USER_HOME", userHome)
	}
	if afterNewSessionCheck != nil {
		afterNewSessionCheck()
	}
	env = setEnv(env, "ACH_LAUNCH_IDENTITY_ENV", strings.Join(identityEnv(account), " "))
	return execLaunchScript(account, env, dir, newSessionShellArgs(command(account), args...))
}

// ResumeSession replaces the current process with the provider CLI resuming
// the named session for account. Claude refuses to resume a conversation
// outside the directory it was recorded in, so dir is where to launch; an empty
// or missing dir falls back to the current directory.
func ResumeSession(account registry.Account, sessionID, dir string) error {
	if sessionID == "" {
		return fmt.Errorf("session id is required")
	}
	args := []string{"--resume", sessionID}
	if account.Provider == "codex" {
		args = []string{"resume", sessionID}
	}
	cwd, err := launchDir(dir)
	if err != nil {
		return err
	}
	return launchThroughShell(account, cwd, args...)
}

// launchBanner is the one line left in the terminal's scrollback above a
// session, so that after the CLI exits it is still visible which account
// the session ran as. The home is included because number and alias can
// both be reassigned, the directory cannot.
func launchBanner(account registry.Account) string {
	label := fmt.Sprintf("%s #%d", registry.ProviderNames[account.Provider], account.Number)
	if account.Alias != "" {
		label += " " + account.Alias
	}
	return fmt.Sprintf("ach 啟動帳號：%s（%s）", label, account.Home)
}

// Login replaces the current process with the provider CLI's login flow.
func Login(account registry.Account) error {
	env, err := environment(account)
	if err != nil {
		return err
	}
	binary, err := exec.LookPath(command(account))
	if err != nil {
		return err
	}
	var args []string
	if account.Provider == "claude" {
		args = []string{"claude", "auth", "login"}
	} else {
		args = []string{"codex", "login"}
	}
	return syscall.Exec(binary, args, env)
}

// AuthStatus reports whether account is currently authenticated, by
// shelling out to the provider CLI's own status command with a 15s timeout.
func AuthStatus(account registry.Account) (bool, error) {
	if _, err := exec.LookPath(command(account)); err != nil {
		return false, err
	}
	env, err := environment(account)
	if err != nil {
		return false, err
	}
	return authStatus(account, env)
}

// NewSessionAuthStatus is AuthStatus with the environment LaunchNew uses, so
// an inherited API key or token cannot stand in for the account's own login.
func NewSessionAuthStatus(account registry.Account) (bool, error) {
	if _, err := exec.LookPath(command(account)); err != nil {
		return false, err
	}
	env, _, err := newSessionEnvironment(account)
	if err != nil {
		return false, err
	}
	return authStatus(account, env)
}

func authStatus(account registry.Account, env []string) (bool, error) {
	var args []string
	if account.Provider == "claude" {
		args = []string{"auth", "status"}
	} else {
		args = []string{"login", "status"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command(account), args...)
	cmd.Env = env
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return false, nil
	}
	return err == nil, nil
}
