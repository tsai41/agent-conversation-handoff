package menu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsai41/agent-conversation-handoff/internal/handoff"
	"github.com/tsai41/agent-conversation-handoff/internal/registry"
	"github.com/tsai41/agent-conversation-handoff/internal/session"
	"github.com/tsai41/agent-conversation-handoff/internal/usage"
)

// captureStdout runs f with os.Stdout redirected to a pipe and returns
// everything it wrote. offerSharedSettings and shareAllAccountSettings print
// directly to os.Stdout rather than returning their report, so this is the
// only way to observe what they told the user.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	real := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	w.Close()
	os.Stdout = real
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func writeScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runWithFakePath(t *testing.T, home string) string {
	t.Helper()
	fakeBin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return fakeBin
}

// reply is one canned fzf invocation: what it prints and what it exits
// with. Exit code 1 with only a query line is how fzf reports "nothing in
// the list matched what was typed", which the session picker treats as a
// conversation id rather than as a failure.
type reply struct {
	stdout   string
	exitCode int
}

func row(path string) reply { return reply{"\n" + path + "\n", 0} }

func typed(query string) reply { return reply{query + "\n", 1} }

func key(k string) reply { return reply{k + "\n", 0} }

func cancel() reply { return reply{"", 130} }

// fakeFzf installs a stub fzf that replays one canned answer per call and
// records the rows and argv of every call, so a whole menu path can be
// driven and then inspected level by level.
func fakeFzf(t *testing.T, home string, replies ...reply) string {
	t.Helper()
	calls := filepath.Join(home, "fzf-calls")
	if err := os.MkdirAll(calls, 0o755); err != nil {
		t.Fatal(err)
	}
	var cases strings.Builder
	for i, r := range replies {
		cases.WriteString(fmt.Sprintf("  %d) printf '%%s' '%s'; exit %d ;;\n",
			i, strings.ReplaceAll(r.stdout, "'", `'\''`), r.exitCode))
	}
	writeScript(t, filepath.Join(home, "bin", "fzf"), fmt.Sprintf(`#!/usr/bin/env bash
state=%q
n=$(cat "$state" 2>/dev/null || echo 0)
echo $((n+1)) > "$state"
cat > %q/rows-$n
printf '%%s\n' "$@" > %q/argv-$n
case $n in
%s  *) exit 130 ;;
esac
`, filepath.Join(home, "fzf-state"), calls, calls, cases.String()))
	return calls
}

func callFile(t *testing.T, calls, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(calls, name))
	if err != nil {
		t.Fatalf("expected fzf call %s: %v", name, err)
	}
	return string(raw)
}

func writeRegistry(t *testing.T, path, claudeHome, codexHome string) {
	t.Helper()
	content := fmt.Sprintf(`{
		"version": 1,
		"next_number": {"claude": 2, "codex": 2},
		"accounts": [
			{"id": "claude-1", "provider": "claude", "number": 1, "home": %q, "alias": ""},
			{"id": "codex-1", "provider": "codex", "number": 1, "home": %q, "alias": ""}
		]
	}`, claudeHome, codexHome)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runMenu drives menu.Run in a child process: it execs into the (faked)
// provider CLI and never returns, so it cannot run in the test process.
func runMenu(t *testing.T, registryPath, dir, stdin string) (string, string, error) {
	t.Helper()
	return runMenuWithUsageDir(t, registryPath, "", dir, stdin)
}

func runMenuWithUsageDir(t *testing.T, registryPath, usageDir, dir, stdin string) (string, string, error) {
	t.Helper()
	return runMenuWithUsageDirFlag(t, registryPath, usageDir, true, dir, stdin)
}

func runMenuWithUsageDirFlag(t *testing.T, registryPath, usageDir string, usageDirExplicit bool, dir, stdin string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperRunMenu")
	cmd.Dir = dir
	env := append(os.Environ(), "GO_WANT_HELPER_MENU_PROCESS=1", "ACH_TEST_REGISTRY="+registryPath, "ACH_TEST_USAGE_DIR="+usageDir)
	if !usageDirExplicit {
		env = append(env, "ACH_TEST_USAGE_DIR_EXPLICIT=0")
	}
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// TestHelperRunMenu is not a real test; it is exec'd as a subprocess so
// menu.Run's exec into the provider CLI doesn't replace the test binary.
func TestHelperRunMenu(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_MENU_PROCESS") != "1" {
		return
	}
	usageDirExplicit := os.Getenv("ACH_TEST_USAGE_DIR_EXPLICIT") != "0"
	if err := Run(os.Getenv("ACH_TEST_REGISTRY"), os.Getenv("ACH_TEST_USAGE_DIR"), usageDirExplicit); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runQuickHandoff drives QuickHandoff in a child process: it execs into the
// (faked) provider CLI and never returns, so it cannot run in the test
// process.
func runQuickHandoff(t *testing.T, registryPath, fragment, project string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperQuickHandoff")
	cmd.Dir = project
	cmd.Env = append(os.Environ(),
		"GO_WANT_HELPER_QUICK_HANDOFF_PROCESS=1",
		"ACH_TEST_REGISTRY="+registryPath,
		"ACH_TEST_FRAGMENT="+fragment,
		"ACH_TEST_PROJECT="+project,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// TestHelperQuickHandoff is not a real test; it is exec'd as a subprocess so
// QuickHandoff's exec into the provider CLI doesn't replace the test binary.
func TestHelperQuickHandoff(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_QUICK_HANDOFF_PROCESS") != "1" {
		return
	}
	err := QuickHandoff(os.Getenv("ACH_TEST_REGISTRY"), os.Getenv("ACH_TEST_FRAGMENT"), os.Getenv("ACH_TEST_PROJECT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Launching an account must hand the CLI process the real stdin untouched.
func TestRunPicksAFunctionBeforeAnAccountThenPassesRealStdinToTheLaunchedCLI(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("chat"), key("claude-1"), row(newChatKey))
	stdinCapture := filepath.Join(home, "stdin-seen")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\nhead -n1 > %q\n", stdinCapture))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "real-stdin-marker\n")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	functions := callFile(t, calls, "rows-0")
	for _, want := range []string{"1. 使用帳號對話", "2. 接手對話", "3. 帳號設定"} {
		if !strings.Contains(functions, want) {
			t.Fatalf("expected the function rows to contain %q, got: %s", want, functions)
		}
	}
	if strings.Contains(functions, "Claude") || strings.Contains(functions, "Codex") {
		t.Fatalf("accounts leaked into the function level: %s", functions)
	}
	if strings.Contains(functions, "離開") {
		t.Fatalf("expected ESC to be the only root-menu exit, got: %s", functions)
	}
	argv := callFile(t, calls, "argv-0")
	if !strings.Contains(argv, "--bind=1:pos(1)+accept,2:pos(2)+accept,3:pos(3)+accept") {
		t.Fatalf("expected numbered bind flag, got argv: %s", argv)
	}
	if strings.Contains(stdout, "主選單") {
		t.Fatalf("expected path bars not to remain in stdout, got: %s", stdout)
	}
	if !strings.Contains(argv, "--header=主選單") {
		t.Fatalf("expected the root path bar in the picker, got argv: %s", argv)
	}

	accounts := callFile(t, calls, "rows-1")
	for _, want := range []string{"1. Claude", "2. Codex"} {
		if !strings.Contains(accounts, want) {
			t.Fatalf("expected the account rows to contain %q, got: %s", want, accounts)
		}
	}
	accountArgv := callFile(t, calls, "argv-1")
	if !strings.Contains(accountArgv, "--header=主選單 > 使用帳號對話") {
		t.Fatalf("expected the second-level path bar in the picker, got argv: %s", accountArgv)
	}
	if !strings.Contains(accountArgv, "--bind=1:pos(1)+accept") {
		t.Fatalf("expected the account level to be numbered too, got argv: %s", accountArgv)
	}

	seen, err := os.ReadFile(stdinCapture)
	if err != nil {
		t.Fatal(err)
	}
	if string(seen) != "real-stdin-marker\n" {
		t.Fatalf("expected claude to see real stdin, got %q", seen)
	}
	if rows := callFile(t, calls, "rows-2"); !strings.HasPrefix(rows, newChatKey+"\t＋ 新開對話\n") {
		t.Fatalf("expected the conversation list to start with the new-conversation row, got: %s", rows)
	}
}

func TestRunResumesTheSelectedAccountSession(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	project, err = os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	projectID := session.ClaudeProjectID(project)
	sessionDir := filepath.Join(claudeHome, "projects", projectID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(sessionDir, "resume.jsonl")
	const sessionID = "aaaaaaaa-1111-4222-8333-44444444abcd"
	if err := os.WriteFile(sessionPath, []byte(fmt.Sprintf(`{"type":"user","sessionId":%q,"timestamp":"2026-09-29T09:00:00Z","message":{"content":"continue this"}}`+"\n", sessionID)), 0o644); err != nil {
		t.Fatal(err)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	calls := fakeFzf(t, home, key("chat"), key("claude-1"), row(sessionPath))
	argvCapture := filepath.Join(home, "claude-argv")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\nprintf '%%s\\n' \"$@\" > %q\n", argvCapture))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	_, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if got, err := os.ReadFile(argvCapture); err != nil || string(got) != "--resume\n"+sessionID+"\n" {
		t.Fatalf("expected claude --resume %s, got %q, err %v", sessionID, got, err)
	}
	if got := callFile(t, calls, "rows-2"); !strings.HasPrefix(got, newChatKey+"\t＋ 新開對話\n") || !strings.Contains(got, sessionPath) {
		t.Fatalf("expected the conversation list to open with the new-conversation row, got %s", got)
	}
}

func evalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestRunResumeByTypedIDLaunchesInTheSessionsRecordedDirectory(t *testing.T) {
	tests := []struct {
		name         string
		recordedGone bool
	}{
		{name: "recorded directory exists"},
		{name: "recorded directory is gone falls back to the current directory", recordedGone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			runWithFakePath(t, home)

			claudeHome := filepath.Join(home, ".claude")
			codexHome := filepath.Join(home, ".codex")
			here := filepath.Join(home, "here")
			elsewhere := filepath.Join(home, "elsewhere")
			for _, dir := range []string{here, elsewhere} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			recorded := elsewhere
			if tt.recordedGone {
				recorded = filepath.Join(home, "deleted")
			}
			sessionDir := filepath.Join(claudeHome, "projects", "-other-project")
			if err := os.MkdirAll(sessionDir, 0o755); err != nil {
				t.Fatal(err)
			}
			const sessionID = "aaaaaaaa-1111-4222-8333-44444444abcd"
			line := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"timestamp":"2026-09-29T09:00:00Z","message":{"content":"continue this"}}`+"\n", sessionID, recorded)
			if err := os.WriteFile(filepath.Join(sessionDir, sessionID+".jsonl"), []byte(line), 0o644); err != nil {
				t.Fatal(err)
			}

			registryPath := filepath.Join(home, "accounts.json")
			writeRegistry(t, registryPath, claudeHome, codexHome)
			fakeFzf(t, home, key("chat"), key("claude-1"), typed("aaaaaaaa"))
			pwdCapture := filepath.Join(home, "claude-pwd")
			writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\npwd -P > %q\n", pwdCapture))
			writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

			if _, stderr, err := runMenu(t, registryPath, here, ""); err != nil {
				t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
			}

			want := elsewhere
			if tt.recordedGone {
				want = here
			}
			want = evalSymlinks(t, want)
			got, err := os.ReadFile(pwdCapture)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(got)) != want {
				t.Fatalf("expected claude to start in %s, got %q", want, got)
			}
		})
	}
}

func TestRunResumeByTypedIDWithSeveralMatchesLaunchesInThePickedSessionsDirectory(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	here := filepath.Join(home, "here")
	firstDir := filepath.Join(home, "first")
	secondDir := filepath.Join(home, "second")
	for _, dir := range []string{here, firstDir, secondDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sessions := []struct {
		id  string
		cwd string
	}{
		{"aaaaaaaa-0000-4222-8333-44444444abcd", firstDir},
		{"aaaaaaaa-2222-4222-8333-44444444abcd", secondDir},
	}
	var paths []string
	for _, s := range sessions {
		dir := filepath.Join(claudeHome, "projects", session.ClaudeProjectID(s.cwd))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":%q,"timestamp":"2026-09-29T09:00:00Z","message":{"content":"continue this"}}`+"\n", s.id, s.cwd)
		path := filepath.Join(dir, s.id+".jsonl")
		if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	fakeFzf(t, home, key("chat"), key("claude-1"), typed("aaaaaaaa"), row(paths[1]))
	argvCapture := filepath.Join(home, "claude-argv")
	pwdCapture := filepath.Join(home, "claude-pwd")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\npwd -P > %q\nprintf '%%s\\n' \"$@\" > %q\n", pwdCapture, argvCapture))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, here, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	got, err := os.ReadFile(pwdCapture)
	if err != nil {
		t.Fatal(err)
	}
	if want := evalSymlinks(t, secondDir); strings.TrimSpace(string(got)) != want {
		t.Fatalf("expected claude to start in %s, got %q", want, got)
	}
	if got, err := os.ReadFile(argvCapture); err != nil || string(got) != "--resume\n"+sessions[1].id+"\n" {
		t.Fatalf("expected claude --resume %s, got %q, err %v", sessions[1].id, got, err)
	}
}

// ESC during first-run setup is a normal exit: nothing has been written, and it
// must not surface as an error with a non-zero exit.
func TestRunExitsCleanlyWhenBootstrapSetupIsCancelled(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	calls := fakeFzf(t, home, cancel(), key("chat"))

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("expected ESC during first-run setup to exit cleanly, got: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if strings.Contains(stderr, "Error:") {
		t.Fatalf("expected no Error: on stderr, got: %s", stderr)
	}
	if !strings.Contains(stdout, "已取消初次設定") {
		t.Fatalf("expected a message confirming the cancelled setup, got: %s", stdout)
	}
	// With no registry written, the root menu would fail on its first
	// action, so the run must end here instead of offering it.
	if _, err := os.Stat(filepath.Join(calls, "rows-1")); err == nil {
		t.Fatal("expected no root menu after a cancelled bootstrap")
	}
	if _, err := os.Stat(registryPath); err == nil {
		t.Fatal("expected no registry file after a cancelled bootstrap")
	}
}

// Selecting 查看用量 must print the table and land back at the root
// picker rather than exiting, since the view only reads files and launches
// nothing.
func TestUsageViewPrintsAndReturnsToTheMenu(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	usageDir := filepath.Join(home, "usage")
	os.MkdirAll(usageDir, 0o755)
	resolvedClaudeHome, err := filepath.EvalSymlinks(claudeHome)
	if err != nil {
		t.Fatal(err)
	}
	checkedAt := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	os.WriteFile(filepath.Join(usageDir, "snapshot.json"), fmt.Appendf(nil, `{
		"version": 1,
		"config_dir": %q,
		"checked_at": %q,
		"five_hour": {"used_percentage": 55.0}
	}`, resolvedClaudeHome, checkedAt), 0o644)

	calls := fakeFzf(t, home, key("usage"), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, home, "\n")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	if !strings.Contains(stdout, "Claude") || !strings.Contains(stdout, "55%") {
		t.Fatalf("expected the usage table to list Claude's matched snapshot, got: %s", stdout)
	}
	if !strings.Contains(stdout, "Codex") {
		t.Fatalf("expected an unmatched account to still be listed, got: %s", stdout)
	}
	if strings.Contains(stdout, "0%") {
		t.Fatalf("expected no window to render as 0%%, got: %s", stdout)
	}
	if !strings.Contains(stdout, usageDir) {
		t.Fatalf("expected the view to state which directory it read, got: %s", stdout)
	}

	// The loop must have come back to the root picker for a second pick
	// ("chat") rather than exiting after printing the table.
	if _, err := os.Stat(filepath.Join(calls, "rows-1")); err != nil {
		t.Fatalf("expected a second root-level pick after the usage view, got: %v", err)
	}
}

// Before the writing program has ever run, the view still prints a table and
// hands the menu back.
func TestUsageViewWithNoSnapshotDirectoryShowsNoDataForEveryAccount(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	usageDir := filepath.Join(home, "usage-not-created-yet")

	calls := fakeFzf(t, home, key("usage"), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, home, "\n")
	if err != nil {
		t.Fatalf("expected the menu to exit 0 with no usage directory at all, got: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "Claude") || !strings.Contains(stdout, "Codex") {
		t.Fatalf("expected both accounts to be listed, got: %s", stdout)
	}
	if strings.Count(stdout, "沒有資料") != 1 || strings.Count(stdout, "不支援") != 2 {
		t.Fatalf("expected the Claude row to have no data and the Codex row to be unsupported, got: %s", stdout)
	}
	if strings.Contains(stdout, "0%") {
		t.Fatalf("expected no window to render as 0%%, got: %s", stdout)
	}
	if !strings.Contains(stdout, "ach usage record") {
		t.Fatalf("expected a hint naming the reference writer, got: %s", stdout)
	}
	if strings.Count(stdout, usageDir) != 1 {
		t.Fatalf("expected the directory to be named exactly once (the reading-from line, not repeated by the no-data hint too), got: %s", stdout)
	}
	if _, err := os.Stat(filepath.Join(calls, "rows-1")); err != nil {
		t.Fatalf("expected a second root-level pick after the usage view, got: %v", err)
	}
}

// An empty snapshot directory reads the same as no directory at all.
func TestUsageViewWithAnEmptySnapshotDirectoryShowsNoDataForEveryAccount(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	usageDir := filepath.Join(home, "usage")
	os.MkdirAll(usageDir, 0o755)

	calls := fakeFzf(t, home, key("usage"), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, home, "\n")
	if err != nil {
		t.Fatalf("expected the menu to exit 0 with an empty usage directory, got: %v\nstderr: %s", err, stderr)
	}
	if strings.Count(stdout, "沒有資料") != 1 || strings.Count(stdout, "不支援") != 2 {
		t.Fatalf("expected the Claude row to have no data and the Codex row to be unsupported, got: %s", stdout)
	}
	if !strings.Contains(stdout, "ach usage record") {
		t.Fatalf("expected a hint naming the reference writer, got: %s", stdout)
	}
	if _, err := os.Stat(filepath.Join(calls, "rows-1")); err != nil {
		t.Fatalf("expected a second root-level pick after the usage view, got: %v", err)
	}
}

// A usageDir that os.ReadDir refuses for a reason other than not existing (here,
// a plain file) is reported, and the menu still comes back.
func TestUsageViewSurvivesAnUnreadableSnapshotDirectory(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	// A plain file where a directory is expected makes os.ReadDir fail with
	// something other than IsNotExist.
	usageDir := filepath.Join(home, "usage-is-a-file")
	os.WriteFile(usageDir, []byte("not a directory"), 0o644)

	calls := fakeFzf(t, home, key("usage"), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, home, "\n")
	if err != nil {
		t.Fatalf("expected the menu to survive an unreadable usage directory, got: %v\nstderr: %s", err, stderr)
	}
	if strings.Count(stdout, "沒有資料") < 1 || strings.Count(stdout, "不支援") != 2 {
		t.Fatalf("expected the Claude row to have no data and the Codex row to be unsupported, got: %s", stdout)
	}
	if !strings.Contains(stdout, usageDir) {
		t.Fatalf("expected the unreadable directory's path to be named, got: %s", stdout)
	}
	if _, err := os.Stat(filepath.Join(calls, "rows-1")); err != nil {
		t.Fatalf("expected a second root-level pick after the usage view, got: %v", err)
	}
}

// The whole point of --print-query: an id typed into the search box is
// used even though it matches nothing in the list. The picker only lists
// the current project's conversations, and here the project has none --
// the conversation was recorded elsewhere, under the other account.
func TestHandoffUsesAnIDTypedIntoTheSearchBox(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	project := filepath.Join(home, "project")
	os.MkdirAll(project, 0o755)
	elsewhere := filepath.Join(home, "elsewhere")
	os.MkdirAll(elsewhere, 0o755)
	resolvedElsewhere, err := filepath.EvalSymlinks(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	codexSessions := filepath.Join(codexHome, "sessions", "2026", "08", "04")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexSessions, 0o755)

	longUUID := "bbbbbbbb-1111-7222-8333-444444444444"
	sessionPath := filepath.Join(codexSessions, "rollout-2026-08-04T14-55-56-"+longUUID+".jsonl")
	os.WriteFile(sessionPath, []byte(fmt.Sprintf(
		`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}`+"\n"+
			`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"carry this on"}]}}`+"\n",
		longUUID, resolvedElsewhere)), 0o644)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	// The source picked is claude-1, but the typed id belongs to codex-1,
	// so the source flips and the target picker offers claude-1 instead.
	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), typed("bbbbbbbb"), key("claude-1"))

	launched := filepath.Join(home, "launched")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf(
		"#!/usr/bin/env bash\nif [ \"$1 $2\" = 'auth status' ]; then exit 0; fi\nprintf '%%s|%%s' \"$CLAUDE_CONFIG_DIR\" \"$*\" > %q\n",
		launched,
	))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	sessionArgv := callFile(t, calls, "argv-2")
	if !strings.Contains(sessionArgv, "--print-query") {
		t.Fatalf("expected the session picker to return its query, got argv: %s", sessionArgv)
	}
	if !strings.Contains(sessionArgv, "目前專案沒有對話") {
		t.Fatalf("expected the scan failure in the picker header, got argv: %s", sessionArgv)
	}
	if rows := callFile(t, calls, "rows-2"); strings.Contains(rows, "輸入對話 ID") {
		t.Fatalf("expected ids to be entered directly in the search box, got: %s", rows)
	}
	if !strings.Contains(stdout, resolvedElsewhere) {
		t.Fatalf("expected a warning naming the conversation's original project, got: %s", stdout)
	}

	launchedContent, err := os.ReadFile(launched)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(launchedContent), "transcript.md") {
		t.Fatalf("expected the claude account to be launched at the new artifact, got %q", launchedContent)
	}
	if !strings.Contains(string(launchedContent), "|-- ") {
		t.Fatalf("expected the prompt after \"--\" so wrapper options cannot consume it, got %q", launchedContent)
	}

	var sourcePath string
	filepath.Walk(filepath.Join(project, ".agent-handoffs"), func(path string, info os.FileInfo, err error) error {
		if err == nil && filepath.Base(path) == "manifest.json" {
			raw, _ := os.ReadFile(path)
			var manifest map[string]any
			json.Unmarshal(raw, &manifest)
			source, _ := manifest["source"].(map[string]any)
			sourcePath, _ = source["path"].(string)
		}
		return nil
	})
	if sourcePath == "" {
		t.Fatal("expected a handoff artifact manifest.json to be created")
	}
	if filepath.Base(sourcePath) != filepath.Base(sessionPath) {
		t.Fatalf("expected the artifact to snapshot the typed conversation, got %q", sourcePath)
	}
}

func TestHandoffPicksSourceThenConversationThenTarget(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	project := filepath.Join(home, "project")
	os.MkdirAll(project, 0o755)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	longUUID := "aaaaaaaa-1111-4222-8333-44444444abcd"
	// The subprocess resolves its cwd via os.Getwd(), which returns the
	// symlink-resolved path (e.g. /private/var/... on macOS), so the
	// session directory must be keyed off the same resolved path.
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(claudeHome, "projects", session.ClaudeProjectID(resolvedProject))
	os.MkdirAll(sessionDir, 0o755)
	os.MkdirAll(codexHome, 0o755)
	sessionPath := filepath.Join(sessionDir, "source.jsonl")
	os.WriteFile(sessionPath, []byte(fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":"continue this"}}`+"\n", longUUID)), 0o644)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), key("codex-1"))

	launched := filepath.Join(home, "launched")
	writeScript(t, filepath.Join(home, "bin", "codex"), fmt.Sprintf(
		"#!/usr/bin/env bash\nif [ \"$1 $2\" = 'login status' ]; then exit 0; fi\nprintf '%%s|%%s' \"$CODEX_HOME\" \"$*\" > %q\n",
		launched,
	))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	if sources := callFile(t, calls, "rows-1"); !strings.Contains(sources, "1. Claude") {
		t.Fatalf("expected a numbered source account level, got: %s", sources)
	}
	if sourceArgv := callFile(t, calls, "argv-1"); !strings.Contains(sourceArgv, "--header=主選單 > 接手對話 > 來源帳號") {
		t.Fatalf("expected the source picker path bar in the picker, got argv: %s", sourceArgv)
	}
	rows := callFile(t, calls, "rows-2")
	if !strings.Contains(rows, "aaaaaaaa…abcd") {
		t.Fatalf("expected truncated session id in rows, got: %s", rows)
	}
	if strings.Contains(rows, longUUID) {
		t.Fatalf("full uuid leaked into session rows: %s", rows)
	}
	if sessionArgv := callFile(t, calls, "argv-2"); !strings.Contains(sessionArgv, "--header=主選單 > 接手對話 > 來源帳號：Claude > 來源對話（1 筆）") {
		t.Fatalf("expected the conversation count in the picker header, got argv: %s", sessionArgv)
	}
	if targetArgv := callFile(t, calls, "argv-3"); !strings.Contains(targetArgv, "--header=主選單 > 接手對話 > 來源帳號：Claude > 目標帳號") {
		t.Fatalf("expected the target picker path bar in the picker, got argv: %s", targetArgv)
	}
	if strings.Contains(stdout, "主選單") {
		t.Fatalf("expected path bars not to remain in stdout, got: %s", stdout)
	}

	launchedContent, err := os.ReadFile(launched)
	if err != nil {
		t.Fatal(err)
	}
	resolvedCodexHome, _ := filepath.Abs(codexHome)
	if !strings.HasPrefix(string(launchedContent), resolvedCodexHome+"|") {
		t.Fatalf("expected launch into codex account, got %q", launchedContent)
	}
	if !strings.Contains(string(launchedContent), "transcript.md") {
		t.Fatalf("expected launch prompt to reference transcript.md, got %q", launchedContent)
	}
}

// ESC on the conversation picker must return to the source-account picker,
// not restart the wizard at the root menu.
func TestHandoffEscAtSessionPickerReturnsToSourcePicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), cancel())
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	sourceAgain := callFile(t, calls, "rows-3")
	if !strings.Contains(sourceAgain, "1. Claude") || !strings.Contains(sourceAgain, "2. Codex") {
		t.Fatalf("expected ESC at the session picker to return to the source picker, got: %s", sourceAgain)
	}
}

// ESC on the target-account picker must return to the conversation picker,
// not all the way back to the source picker.
func TestHandoffEscAtTargetPickerReturnsToSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	project := filepath.Join(home, "project")
	os.MkdirAll(project, 0o755)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	longUUID := "aaaaaaaa-1111-4222-8333-44444444abcd"
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(claudeHome, "projects", session.ClaudeProjectID(resolvedProject))
	os.MkdirAll(sessionDir, 0o755)
	os.MkdirAll(codexHome, 0o755)
	sessionPath := filepath.Join(sessionDir, "source.jsonl")
	os.WriteFile(sessionPath, []byte(fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":"continue this"}}`+"\n", longUUID)), 0o644)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), cancel())
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	sessionAgain := callFile(t, calls, "rows-4")
	if !strings.Contains(sessionAgain, "aaaaaaaa…abcd") {
		t.Fatalf("expected ESC at the target picker to return to the session picker, got: %s", sessionAgain)
	}
}

func TestQuickHandoffByIDFindsClaudeConversationAndLaunchesCodex(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	projectID := session.ClaudeProjectID(resolvedProject)
	claudeProjectDir := filepath.Join(claudeHome, "projects", projectID)
	if err := os.MkdirAll(claudeProjectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}

	id := "bbbbbbbb-1111-7222-8333-444444444444"
	sessionPath := filepath.Join(claudeProjectDir, id+".jsonl")
	content := fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":"continue this"}}`+"\n", id)
	if err := os.WriteFile(sessionPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	launched := filepath.Join(home, "launched")
	writeScript(t, filepath.Join(home, "bin", "codex"), fmt.Sprintf(
		"#!/usr/bin/env bash\nif [ \"$1 $2\" = 'login status' ]; then exit 0; fi\nprintf '%%s|%%s' \"$CODEX_HOME\" \"$*\" > %q\n", launched,
	))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runQuickHandoff(t, registryPath, "bbbbbbbb", project); err != nil {
		t.Fatalf("quick handoff failed: %v\nstderr: %s", err, stderr)
	}
	launchedContent, err := os.ReadFile(launched)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(launchedContent), "transcript.md") {
		t.Fatalf("expected codex to launch from the artifact, got %q", launchedContent)
	}
}

// A new account's home has no onboarding state, so `claude auth login`
// leaves the first interactive run asking to log in all over again. Adding
// an account therefore ends in the plain CLI, where that one prompt is the
// only login the user sees.
func TestAddingAnAccountEndsInThePlainCLINotTheLoginSubcommand(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	fakeFzf(t, home,
		key("accounts"), key("add"), key("claude"), key("confirm"), typed(""), key("own"))
	argvCapture := filepath.Join(home, "claude-argv")
	writeScript(t, filepath.Join(home, "bin", "claude"),
		fmt.Sprintf("#!/usr/bin/env bash\nprintf '%%s\\n' \"$0\" \"$@\" > %q\n", argvCapture))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	raw, err := os.ReadFile(argvCapture)
	if err != nil {
		t.Fatalf("expected the menu to exec the claude CLI: %v", err)
	}
	argv := strings.Fields(string(raw))
	if len(argv) != 1 {
		t.Fatalf("expected the CLI to be launched with no arguments, got %v", argv)
	}

	r, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.FindAccount(r, "claude-2"); err != nil {
		t.Fatalf("expected the new account to be registered: %v", err)
	}
}

// A bare source account has nothing to share, which is not the same thing
// as every account already sharing settings -- the summary must say so
// distinctly rather than claiming sharing that never happened.
func TestShareAllAccountSettingsReportsABareSourceDistinctly(t *testing.T) {
	home := t.TempDir()
	claude1 := filepath.Join(home, "claude-1")
	claude2 := filepath.Join(home, "claude-2")
	if err := os.MkdirAll(claude1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claude2, 0o755); err != nil {
		t.Fatal(err)
	}
	r := registry.Registry{Accounts: []registry.Account{
		{ID: "claude-1", Provider: "claude", Number: 1, Home: claude1},
		{ID: "claude-2", Provider: "claude", Number: 2, Home: claude2},
	}}

	out := captureStdout(t, func() { shareAllAccountSettings(r) })

	if strings.Contains(out, "所有帳號都已經在共用設定了") {
		t.Fatalf("expected a bare source not to be reported as already shared, got: %s", out)
	}
	if !strings.Contains(out, "沒有可共用的設定") {
		t.Fatalf("expected a message naming the bare source, got: %s", out)
	}
	if _, err := os.Lstat(filepath.Join(claude2, "settings.json")); !os.IsNotExist(err) {
		t.Fatal("expected nothing to have been linked from a bare source")
	}
}

// Entries that were already shared count toward the summary's total.
func TestOfferSharedSettingsCountsAlreadySharedEntriesInTheTotal(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	fakeFzf(t, home, key("share"))

	sourceHome := filepath.Join(home, "claude-1")
	targetHome := filepath.Join(home, "claude-2")
	if err := os.MkdirAll(sourceHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetHome, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"settings.json", "settings.local.json"} {
		if err := os.WriteFile(filepath.Join(sourceHome, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"skills", "commands", "agents", "plugins"} {
		if err := os.MkdirAll(filepath.Join(sourceHome, name, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// settings.local.json, skills, commands and plugins already point at
	// the source, as a previous share would have left them.
	for _, name := range []string{"settings.local.json", "skills", "commands", "plugins"} {
		if err := os.Symlink(filepath.Join(sourceHome, name), filepath.Join(targetHome, name)); err != nil {
			t.Fatal(err)
		}
	}
	// agents is the account's own directory, which offerSharedSettings (no
	// replace) must refuse. settings.json is left missing so it links fresh.
	if err := os.MkdirAll(filepath.Join(targetHome, "agents", "mine"), 0o755); err != nil {
		t.Fatal(err)
	}

	r := registry.Registry{Accounts: []registry.Account{
		{ID: "claude-1", Provider: "claude", Number: 1, Home: sourceHome},
		{ID: "claude-2", Provider: "claude", Number: 2, Home: targetHome},
	}}
	target := registry.Account{ID: "claude-2", Provider: "claude", Number: 2, Home: targetHome}

	out := captureStdout(t, func() { offerSharedSettings(r, target, "", false) })

	if !strings.Contains(out, "5/6 個項目") {
		t.Fatalf("expected the summary to count all six entries, got: %s", out)
	}
	if strings.Contains(out, "1/2 個項目") {
		t.Fatalf("expected the old under-reporting fraction not to appear, got: %s", out)
	}
}

func TestResolveUsageDirPrefersExplicitFlagOverStored(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	if _, err := registry.SetUsageDir(registryPath, filepath.Join(dir, "stored-usage")); err != nil {
		t.Fatal(err)
	}

	flagValue := filepath.Join(dir, "flag-usage")
	if got := ResolveUsageDir(registryPath, flagValue, true); got != flagValue {
		t.Fatalf("expected an explicit flag to win over the stored setting, got %q", got)
	}
}

func TestResolveUsageDirUsesStoredValueWhenNoFlagPassed(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	stored := filepath.Join(dir, "stored-usage")
	if _, err := registry.SetUsageDir(registryPath, stored); err != nil {
		t.Fatal(err)
	}

	builtinDefault := filepath.Join(dir, "builtin-default")
	if got := ResolveUsageDir(registryPath, builtinDefault, false); got != stored {
		t.Fatalf("expected the stored setting to be used when the flag was not explicit, got %q", got)
	}
}

func TestResolveUsageDirFallsBackToBuiltinDefaultWhenNothingStored(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "accounts.json")
	builtinDefault := filepath.Join(dir, "builtin-default")

	if got := ResolveUsageDir(registryPath, builtinDefault, false); got != builtinDefault {
		t.Fatalf("expected the built-in default when nothing is stored, got %q", got)
	}
}

func TestResolveUsageDirMatchesTheWritersDirForATildeUsageDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	registryPath := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(registryPath, []byte(`{"version":1,"next_number":{"claude":1,"codex":1},"accounts":[],"usage_dir":"~/x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(home, "builtin-default")

	want := filepath.Join(home, "x")
	if got := ResolveUsageDir(registryPath, fallback, false); got != want {
		t.Fatalf("menu resolved %q, want %q", got, want)
	}
	if got := usage.ResolveRecordDir(registryPath, fallback, false); got != want {
		t.Fatalf("writer resolved %q, want %q", got, want)
	}
}

func TestResolveUsageDirAndTheWriterAgreeOnASchemaInvalidRegistry(t *testing.T) {
	registryPath := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(registryPath, []byte(`{"version":99,"next_number":{"claude":1,"codex":1},"accounts":[],"usage_dir":"/stored"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := "/builtin-default"

	if got := ResolveUsageDir(registryPath, fallback, false); got != fallback {
		t.Fatalf("menu resolved %q, want the built-in default", got)
	}
	if got := usage.ResolveRecordDir(registryPath, fallback, false); got != fallback {
		t.Fatalf("writer resolved %q, want the built-in default", got)
	}
}

// Setting the usage directory from 帳號設定 must persist to the registry and
// tell the user what it is now set to, without breaking the numbered
// shortcuts around it (the picker still offers "back" and reaches "chat").
func TestManageAccountsSetsUsageDirectoryAndReportsIt(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	customUsageDir := filepath.Join(home, "custom-usage")

	calls := fakeFzf(t, home, key("accounts"), key("usage-dir"), typed(customUsageDir), cancel(), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	actions := callFile(t, calls, "rows-1")
	if !strings.Contains(actions, "用量資料目錄") {
		t.Fatalf("expected 帳號設定 to offer setting the usage directory, got: %s", actions)
	}
	if !strings.Contains(stdout, "用量資料目錄已設定為：~/"+filepath.Base(customUsageDir)) {
		t.Fatalf("expected the new directory to be reported back under ~, got: %s", stdout)
	}
	if strings.Contains(stdout, "主選單 > 帳號設定 > 用量資料目錄") {
		t.Fatalf("expected the input path bar not to remain in stdout, got: %s", stdout)
	}
	inputArgv := callFile(t, calls, "argv-2")
	if !strings.Contains(inputArgv, "--header=主選單 > 帳號設定 > 用量資料目錄") {
		t.Fatalf("expected the input path bar in the picker, got argv: %s", inputArgv)
	}

	updated, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if updated.UsageDir != customUsageDir {
		t.Fatalf("expected the registry to store %q, got %q", customUsageDir, updated.UsageDir)
	}
}

// An empty input at the usage-directory prompt clears a previously stored
// setting rather than storing an empty path.
func TestManageAccountsClearsUsageDirectoryOnEmptyInput(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	if _, err := registry.SetUsageDir(registryPath, filepath.Join(home, "already-stored")); err != nil {
		t.Fatal(err)
	}

	fakeFzf(t, home, key("accounts"), key("usage-dir"), typed(""), cancel(), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "已清除") {
		t.Fatalf("expected a message confirming the setting was cleared, got: %s", stdout)
	}

	updated, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if updated.UsageDir != "" {
		t.Fatalf("expected an empty input to clear the stored directory, got %q", updated.UsageDir)
	}
}

func writeRegistryTwoClaudeAccounts(t *testing.T, path, claude1Home, claude2Home, codexHome string) {
	t.Helper()
	content := fmt.Sprintf(`{
		"version": 1,
		"next_number": {"claude": 3, "codex": 2},
		"accounts": [
			{"id": "claude-1", "provider": "claude", "number": 1, "home": %q, "alias": ""},
			{"id": "claude-2", "provider": "claude", "number": 2, "home": %q, "alias": ""},
			{"id": "codex-1", "provider": "codex", "number": 1, "home": %q, "alias": ""}
		]
	}`, claude1Home, claude2Home, codexHome)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestManageAccountsOffersTrustAction(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("sync"), cancel(), cancel(), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	actions := callFile(t, calls, "rows-2")
	if !strings.Contains(actions, "同步專案信任到其他帳號") {
		t.Fatalf("expected 帳號設定 to offer 同步專案信任到其他帳號, got: %s", actions)
	}
}

// A run that fills a field a target project is missing must write it into
// that target's .claude.json, back the original up first, and report both.
func TestManageAccountsTrustFillsAndReportsField(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claude1Home := filepath.Join(home, ".claude")
	claude2Home := filepath.Join(home, ".claude-2")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claude1Home, 0o755)
	os.MkdirAll(claude2Home, 0o755)
	os.MkdirAll(codexHome, 0o755)

	// The primary's home is $HOME/.claude, which Claude Code runs with
	// CLAUDE_CONFIG_DIR unset -- its .claude.json is $HOME/.claude.json.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"projects": {"/repo/a": {"hasTrustDialogAccepted": true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claude2Home, ".claude.json"), []byte(`{"projects": {"/repo/a": {"someKey": "keep"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistryTwoClaudeAccounts(t, registryPath, claude1Home, claude2Home, codexHome)

	fakeFzf(t, home, key("accounts"), key("sync"), key("trust"), key("claude-1"), key("confirm"), cancel(), cancel(), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "已補上") || !strings.Contains(stdout, "原設定已備份到") {
		t.Fatalf("expected a report naming what was filled and the backup, got: %s", stdout)
	}
	raw, err := os.ReadFile(filepath.Join(claude2Home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "hasTrustDialogAccepted") {
		t.Fatalf("expected the target's .claude.json to gain the missing field, got: %s", raw)
	}
	if !strings.Contains(string(raw), "keep") {
		t.Fatalf("expected the target's existing project key to survive, got: %s", raw)
	}
}

// A codex source must be refused before any file is touched, with no
// confirmation step offered.
func TestManageAccountsTrustWithOneClaudeAccountExplainsAndTouchesNothing(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	claudeJSON := `{"projects": {"/repo/a": {"hasTrustDialogAccepted": true}}}`
	if err := os.WriteFile(filepath.Join(claudeHome, ".claude.json"), []byte(claudeJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("sync"), key("trust"), cancel(), cancel(), cancel())
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "沒有其他 Claude 帳號可以同步") {
		t.Fatalf("expected an explanation that there is nothing to sync, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, "--header=主選單 > 帳號設定 > 跨帳號同步\n") {
		t.Fatalf("expected 跨帳號同步 to reopen without a source picker, got argv: %s", argv)
	}
	raw, err := os.ReadFile(filepath.Join(claudeHome, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != claudeJSON {
		t.Fatal("a trust sync with nothing to sync modified the claude account's .claude.json")
	}
}

func TestManageAccountsTrustOffersOnlyClaudeSources(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claude1Home := filepath.Join(home, ".claude")
	claude2Home := filepath.Join(home, ".claude-2")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{claude1Home, claude2Home, codexHome} {
		os.MkdirAll(dir, 0o755)
	}
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistryTwoClaudeAccounts(t, registryPath, claude1Home, claude2Home, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("sync"), key("trust"), cancel(), cancel(), cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	rows := callFile(t, calls, "rows-3")
	if strings.Contains(rows, "codex-1") || !strings.Contains(rows, "claude-1") || !strings.Contains(rows, "claude-2") {
		t.Fatalf("expected only Claude accounts as trust sources, got: %s", rows)
	}
}

func TestChatWithASingleUsableAccountSkipsTheAccountPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	// Only claude is installed, so codex-1 is not offered. PATH is cut down
	// to the fake bin so a real codex on this machine does not count.
	fakeBin := filepath.Join(home, "bin")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+"/usr/bin:/bin")
	writeScript(t, filepath.Join(fakeBin, "claude"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home, key("chat"), cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	argv := callFile(t, calls, "argv-1")
	if !strings.Contains(argv, "--prompt=選擇對話或輸入 ID：") || !strings.Contains(argv, "--header=主選單 > 使用帳號對話 > Claude") {
		t.Fatalf("expected the conversation list naming the only account, got argv: %s", argv)
	}
	if argv := callFile(t, calls, "argv-2"); !strings.Contains(argv, "--prompt=選擇功能：") {
		t.Fatalf("expected ESC to return to the root menu, got argv: %s", argv)
	}
}

// Choosing cancel at the confirmation step must leave every target's
// .claude.json byte-identical and create no backup.
func TestManageAccountsTrustCancelWritesNothing(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)

	claude1Home := filepath.Join(home, ".claude")
	claude2Home := filepath.Join(home, ".claude-2")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claude1Home, 0o755)
	os.MkdirAll(claude2Home, 0o755)
	os.MkdirAll(codexHome, 0o755)

	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"projects": {"/repo/a": {"hasTrustDialogAccepted": true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	targetDoc := `{"projects": {"/repo/a": {"someKey": "keep"}}}`
	if err := os.WriteFile(filepath.Join(claude2Home, ".claude.json"), []byte(targetDoc), 0o644); err != nil {
		t.Fatal(err)
	}

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistryTwoClaudeAccounts(t, registryPath, claude1Home, claude2Home, codexHome)

	fakeFzf(t, home, key("accounts"), key("sync"), key("trust"), key("claude-1"), key("cancel"), cancel(), cancel(), key("chat"), key("claude-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(stdout, "已補上") {
		t.Fatalf("expected no sync report after cancel, got: %s", stdout)
	}
	raw, err := os.ReadFile(filepath.Join(claude2Home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != targetDoc {
		t.Fatalf("cancel modified the target: %s", raw)
	}
	entries, err := os.ReadDir(claude2Home)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".bak-") {
			t.Fatalf("cancel left a backup: %s", e.Name())
		}
	}
}

func writeArchivedRegistry(t *testing.T, path, claudeHome, codexHome string) {
	t.Helper()
	content := fmt.Sprintf(`{
		"version": 1,
		"next_number": {"claude": 2, "codex": 2},
		"accounts": [
			{"id": "claude-1", "provider": "claude", "number": 1, "home": %q, "alias": "", "archived": true},
			{"id": "codex-1", "provider": "codex", "number": 1, "home": %q, "alias": ""}
		]
	}`, claudeHome, codexHome)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An archived account stays selectable in the chat picker; it is only listed
// after the others and labelled.
func TestChatPickerListsArchivedAccountLastWithSuffixAndStaysSelectable(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeArchivedRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("chat"), key("claude-1"), row(newChatKey))
	launched := filepath.Join(home, "claude-launched")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\ntouch %q\n", launched))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	lines := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-1")), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "1. Codex") || !strings.Contains(lines[1], "2. Claude（已封存）") {
		t.Fatalf("expected Codex first and the archived Claude last with its suffix, got: %v", lines)
	}
	if _, err := os.Stat(launched); err != nil {
		t.Fatalf("expected the archived account to launch, got: %v", err)
	}
}

func TestHandoffTargetPickerListsArchivedAccountLast(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	project := filepath.Join(home, "project")
	os.MkdirAll(project, 0o755)
	claude1Home := filepath.Join(home, ".claude")
	claude2Home := filepath.Join(home, ".claude-2")
	codexHome := filepath.Join(home, ".codex")
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(claude1Home, "projects", session.ClaudeProjectID(resolvedProject))
	os.MkdirAll(sessionDir, 0o755)
	os.MkdirAll(claude2Home, 0o755)
	os.MkdirAll(codexHome, 0o755)
	sessionPath := filepath.Join(sessionDir, "source.jsonl")
	os.WriteFile(sessionPath, []byte(`{"type":"user","sessionId":"aaaaaaaa-1111-4222-8333-44444444abcd","message":{"content":"continue this"}}`+"\n"), 0o644)

	registryPath := filepath.Join(home, "accounts.json")
	writeRegistryTwoClaudeAccounts(t, registryPath, claude1Home, claude2Home, codexHome)
	r, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	r.Accounts[1].Archived = true
	if err := registry.Save(registryPath, r); err != nil {
		t.Fatal(err)
	}

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), key("codex-1"))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nif [ \"$1 $2\" = 'login status' ]; then exit 0; fi\n")
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")

	if _, stderr, err := runMenu(t, registryPath, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	lines := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-3")), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "Codex") || !strings.Contains(lines[1], "Claude · 2（已封存）") {
		t.Fatalf("expected Codex first and the archived Claude last in the target picker, got: %v", lines)
	}
}

func TestManageAccountsArchiveTogglesAndRoundTrips(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home,
		key("accounts"), key("manage"), key("claude-1"), key("archive"), cancel(),
		key("claude-1"), key("archive"),
		cancel(), cancel(), cancel(), cancel())
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	if first := callFile(t, calls, "rows-3"); !strings.Contains(first, "archive\t3. 封存\n") {
		t.Fatalf("expected an active account to offer only 封存, got: %s", first)
	}
	if second := callFile(t, calls, "rows-4"); !strings.Contains(second, "archive\t3. 解除封存\n") {
		t.Fatalf("expected an archived account to offer only 解除封存, got: %s", second)
	}
	if !strings.Contains(stdout, "已封存「Claude」，資料與對話紀錄都沒動。") {
		t.Fatalf("expected the archive confirmation, got: %s", stdout)
	}
	// The second pick happens with claude-1 archived, so it is listed last.
	second := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-5")), "\n")
	if len(second) != 2 || !strings.Contains(second[0], "Codex") || !strings.Contains(second[1], "Claude（已封存）") {
		t.Fatalf("expected the picker to list the archived account last, got: %v", second)
	}
	if !strings.Contains(stdout, "已解除封存「Claude」。") {
		t.Fatalf("expected the unarchive confirmation, got: %s", stdout)
	}

	updated, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Accounts[0].Archived {
		t.Fatalf("expected the second toggle to unarchive the account: %+v", updated.Accounts)
	}
	if _, err := os.Stat(claudeHome); err != nil {
		t.Fatalf("archiving must not touch the account directory: %v", err)
	}
}

func TestUsageViewListsArchivedAccountLast(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeArchivedRegistry(t, registryPath, claudeHome, codexHome)

	fakeFzf(t, home, key("usage"), key("chat"), key("codex-1"), row(newChatKey))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	stdout, stderr, err := runMenuWithUsageDir(t, registryPath, filepath.Join(home, "usage"), home, "\n")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	codexAt := strings.Index(stdout, "Codex")
	claudeAt := strings.Index(stdout, "已封存")
	if codexAt < 0 || claudeAt < 0 || codexAt > claudeAt || strings.Contains(stdout, "Claude（已封存）") {
		t.Fatalf("expected the archived account to stay in the usage view, last, got: %s", stdout)
	}
}

func TestHandoffSourcePickerOrdersByAccountNumber(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	calls := fakeFzf(t, home, key("claude-2"))
	r := registry.Registry{Accounts: []registry.Account{
		{ID: "claude-10", Provider: "claude", Number: 10},
		{ID: "codex-1", Provider: "codex", Number: 1},
		{ID: "claude-1", Provider: "claude", Number: 1, Archived: true},
		{ID: "claude-2", Provider: "claude", Number: 2},
	}}

	if _, err := chooseSourceAccount(r, map[string]string{}, filepath.Join(home, "usage")); err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, line := range strings.Split(strings.TrimSpace(callFile(t, calls, "rows-0")), "\n") {
		got = append(got, strings.SplitN(line, "\t", 2)[0])
	}
	want := []string{"claude-2", "claude-10", "codex-1", "claude-1"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("source order = %v, want %v", got, want)
	}
}

func TestEveryAccountPickerListsAccountsInTheSameOrder(t *testing.T) {
	home := t.TempDir()
	fakeBin := runWithFakePath(t, home)
	writeScript(t, filepath.Join(fakeBin, "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(fakeBin, "codex"), "#!/usr/bin/env bash\nexit 0\n")
	calls := fakeFzf(t, home, key("claude-1"), key("claude-1"), key("claude-1"))
	r := registry.Registry{Accounts: []registry.Account{
		{ID: "claude-1", Provider: "claude", Number: 1},
		{ID: "codex-1", Provider: "codex", Number: 1},
		{ID: "claude-2", Provider: "claude", Number: 2},
	}}
	labels := accountLabels(r)

	usageDir := filepath.Join(home, "usage")
	if _, err := chooseSourceAccount(r, labels, usageDir); err != nil {
		t.Fatal(err)
	}
	if _, err := chooseTargetExcluding(r, labels, "", "", usageDir); err != nil {
		t.Fatal(err)
	}
	if _, err := chooseRegisteredAccount(r, "", ""); err != nil {
		t.Fatal(err)
	}

	want := "claude-1 claude-2 codex-1"
	for _, name := range []string{"rows-0", "rows-1", "rows-2"} {
		var got []string
		for _, line := range strings.Split(strings.TrimSpace(callFile(t, calls, name)), "\n") {
			got = append(got, strings.SplitN(line, "\t", 2)[0])
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("%s order = %v, want %s", name, got, want)
		}
	}
}

func TestHandoffWithAnUnmatchedTypedIDReopensTheSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	project := filepath.Join(home, "project")
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{project, claudeHome, codexHome} {
		os.MkdirAll(dir, 0o755)
	}
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), typed("zzzzzzzz"), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("expected a mistyped id not to end the run: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：找不到 ID 為「zzzzzzzz」的對話。") {
		t.Fatalf("expected the unmatched id to be reported, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, crumbSession) {
		t.Fatalf("expected the session picker to reopen after the unmatched id, got argv: %s", argv)
	}
}

func TestManageAccountsStaysOpenWhenAnActionFails(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryDir := filepath.Join(home, "registry")
	os.MkdirAll(registryDir, 0o755)
	registryPath := filepath.Join(registryDir, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	// A read-only registry directory makes the lock file, and so the write,
	// fail while the registry itself stays readable.
	if err := os.Chmod(registryDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(registryDir, 0o755) })

	calls := fakeFzf(t, home, key("accounts"), key("usage-dir"), typed(filepath.Join(home, "usage")), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("expected a failed write not to end the run: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：") {
		t.Fatalf("expected the failure to be reported, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, "--prompt=選擇動作：") {
		t.Fatalf("expected 帳號設定 to reopen after the failure, got argv: %s", argv)
	}
}

func TestChatEscStepsBackOneLevelAtATime(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home,
		key("chat"), key("claude-1"), cancel(),
		key("claude-1"), cancel(),
		cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	want := []string{
		"選擇功能：", "選擇帳號：", "選擇對話或輸入 ID：",
		"選擇帳號：", "選擇對話或輸入 ID：",
		"選擇帳號：", "選擇功能：",
	}
	for i, prompt := range want {
		if argv := callFile(t, calls, fmt.Sprintf("argv-%d", i)); !strings.Contains(argv, "--prompt="+prompt) {
			t.Fatalf("fzf call %d: expected prompt %q, got argv: %s", i, prompt, argv)
		}
	}
}

func TestChatResumeWithAnUnmatchedTypedIDReopensTheSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home, key("chat"), key("claude-1"), typed("zzzzzzzz"), cancel(), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("expected a mistyped id not to end the run: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：找不到 ID 為「zzzzzzzz」的對話。") {
		t.Fatalf("expected the unmatched id to be reported, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, "--prompt=選擇對話或輸入 ID：") {
		t.Fatalf("expected the session picker to reopen, got argv: %s", argv)
	}
}

func TestRemovingAnAccountNamesItDefaultsToCancelAndReportsTheResult(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("manage"), key("claude-1"), key("remove"), key("confirm"), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	rows := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-4")), "\n")
	if argv := callFile(t, calls, "argv-5"); !strings.Contains(argv, "--prompt=選擇帳號：") {
		t.Fatalf("expected removal to return to the account picker, got argv: %s", argv)
	}
	if len(rows) != 2 || !strings.HasPrefix(rows[0], "cancel\t") || !strings.Contains(rows[1], "移除「Claude」") {
		t.Fatalf("expected 取消 first and the confirmation to name the account, got: %v", rows)
	}
	if !strings.Contains(stdout, "已移除「Claude」，帳號資料保留在 ") {
		t.Fatalf("expected the removal to be reported, got: %s", stdout)
	}
	updated, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.FindAccount(updated, "claude-1"); err == nil {
		t.Fatal("expected claude-1 to be removed from the registry")
	}
}

func TestRenamingAnAccountReportsTheResult(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("manage"), key("claude-1"), key("rename"), typed("work"), cancel(), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "已更新「Claude」的 alias。") {
		t.Fatalf("expected the rename to be reported, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-5"); !strings.Contains(argv, "--header=主選單 > 帳號設定 > 管理帳號 > Claude\n") {
		t.Fatalf("expected the rename to return to the same account's actions, got argv: %s", argv)
	}
}

func TestSessionListCrumbSaysWhatTheListHolds(t *testing.T) {
	three := make([]session.Candidate, 3)
	tests := []struct {
		name    string
		listing session.CandidateList
		err     error
		want    string
	}{
		{"no sessions directory", session.CandidateList{}, fmt.Errorf("%w: /x", session.ErrNoSessions), "P（目前專案沒有對話）"},
		{"empty listing", session.CandidateList{}, nil, "P（目前專案沒有對話）"},
		{"read failure", session.CandidateList{}, fmt.Errorf("boom"), "P（無法讀取對話：boom）"},
		{"all shown", session.CandidateList{Candidates: three, Total: 3}, nil, "P（3 筆）"},
		{"truncated", session.CandidateList{Candidates: three, Total: 40}, nil, "P（40 筆，顯示最新 3 筆）"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionListCrumb("P", tt.listing, tt.err); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEveryPickerPinsTheLayoutAndTextInputHidesTheMatchCount(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	// root, 帳號設定, account picker, alias input, then back out; then the
	// handoff source and conversation pickers.
	calls := fakeFzf(t, home,
		key("accounts"), key("manage"), key("claude-1"), key("rename"), cancel(), cancel(), cancel(), cancel(),
		key("handoff"), key("claude-1"), cancel(), cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	for i := 0; i <= 10; i++ {
		if argv := callFile(t, calls, fmt.Sprintf("argv-%d", i)); !strings.Contains(argv, "--layout=reverse") {
			t.Fatalf("fzf call %d: expected a pinned reverse layout, got argv: %s", i, argv)
		}
	}
	input := callFile(t, calls, "argv-4")
	if !strings.Contains(input, "--info=hidden") || !strings.Contains(input, "--no-separator") {
		t.Fatalf("expected the text input to hide the match count, got argv: %s", input)
	}
	if picker := callFile(t, calls, "argv-10"); strings.Contains(picker, "--info=hidden") {
		t.Fatalf("expected the conversation picker to keep its match count, got argv: %s", picker)
	}
}

func TestEveryPickerShowsAKeyHintUnderThePathBar(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home,
		key("accounts"), key("manage"), key("claude-1"), key("rename"), cancel(), cancel(), cancel(), cancel(),
		key("handoff"), key("claude-1"), cancel(), cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	want := map[int]string{
		0:  "--header=主選單\n數字鍵直接選 · ESC 離開\n",
		1:  "--header=主選單 > 帳號設定\n數字鍵直接選 · ESC 回上一層\n",
		4:  "\nEnter 確認 · ESC 取消\n",
		10: "\n打字搜尋，或直接輸入對話 ID · ESC 回上一層\n",
	}
	for i, hint := range want {
		if argv := callFile(t, calls, fmt.Sprintf("argv-%d", i)); !strings.Contains(argv, hint) {
			t.Fatalf("fzf call %d: expected %q in argv, got: %s", i, hint, argv)
		}
	}
}

func TestChatWithATooShortTypedIDReopensTheSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home, key("chat"), key("claude-1"), typed("ab"), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("expected a too-short id not to end the run: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：對話 ID 至少要輸入 4 個字元。") {
		t.Fatalf("expected the short id to be reported, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, "--prompt=選擇對話或輸入 ID：") {
		t.Fatalf("expected the session picker to reopen, got argv: %s", argv)
	}
}

func TestHandoffWithATooShortTypedIDReopensTheSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	project := filepath.Join(home, "project")
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{project, claudeHome, codexHome} {
		os.MkdirAll(dir, 0o755)
	}
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), typed("ab"), cancel(), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("expected a too-short id not to end the run: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：對話 ID 至少要輸入 4 個字元。") || strings.Contains(stdout, "無法搜尋") {
		t.Fatalf("expected one short-id reminder, not a per-account search failure, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, crumbSession) {
		t.Fatalf("expected the session picker to reopen, got argv: %s", argv)
	}
}

func TestAccountSettingsGroupsItsActionsIntoFourEntries(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	os.MkdirAll(claudeHome, 0o755)
	os.MkdirAll(codexHome, 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)

	calls := fakeFzf(t, home, key("accounts"), key("sync"), cancel(), cancel(), cancel())
	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	rows := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-1")), "\n")
	want := []string{"add\t1. 新增帳號", "manage\t2. 管理帳號", "sync\t3. 跨帳號同步", "usage-dir\t4. 用量資料目錄"}
	if strings.Join(rows, "|") != strings.Join(want, "|") {
		t.Fatalf("expected 帳號設定 to list %v, got %v", want, rows)
	}
	// ESC in 跨帳號同步 steps back to 帳號設定, not out of it.
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, "--header=主選單 > 帳號設定\n") {
		t.Fatalf("expected ESC in 跨帳號同步 to return to 帳號設定, got argv: %s", argv)
	}
}

// existingAccountHome sets up a registered first Claude account with its own
// settings.json, plus an unregistered ~/.claude-3 that was already used and
// so has a settings.json of its own.
func existingAccountHome(t *testing.T) (home, registryPath, sourceHome, existingHome, launched string) {
	t.Helper()
	home = t.TempDir()
	runWithFakePath(t, home)
	sourceHome = filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	existingHome = filepath.Join(home, ".claude-3")
	for _, dir := range []string{sourceHome, codexHome, existingHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceHome, "settings.json"), []byte(`{"shared":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existingHome, "settings.json"), []byte(`{"own":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	registryPath = filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, sourceHome, codexHome)
	launched = filepath.Join(home, "claude-launched")
	writeScript(t, filepath.Join(home, "bin", "claude"), fmt.Sprintf("#!/usr/bin/env bash\ntouch %q\n", launched))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")
	return home, registryPath, sourceHome, existingHome, launched
}

// An existing account directory was usually logged in already, and has
// settings of its own. Adding it registers it and offers the shared
// settings, replacing its own entries only after moving them aside.
func TestAddingAnExistingDirectorySharesSettingsAndBacksUpItsOwn(t *testing.T) {
	home, registryPath, sourceHome, existingHome, launched := existingAccountHome(t)
	calls := fakeFzf(t, home,
		key("accounts"), key("add"), key("claude"), key("existing|"+existingHome), typed(""), key("share"),
		cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	dirs := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-3")), "\n")
	if len(dirs) != 2 || !strings.HasPrefix(dirs[0], "existing|"+existingHome+"\t") || !strings.HasPrefix(dirs[1], "new\t") {
		t.Fatalf("expected the found directory first and a new one last, got %v", dirs)
	}
	shareRows := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-5")), "\n")
	if len(shareRows) != 2 || !strings.HasPrefix(shareRows[0], "own\t") || !strings.Contains(shareRows[1], "原本的設定會備份") {
		t.Fatalf("expected keeping first and the share row to mention the backup, got %v", shareRows)
	}
	link, err := os.Readlink(filepath.Join(existingHome, "settings.json"))
	if err != nil || link != filepath.Join(sourceHome, "settings.json") {
		t.Fatalf("expected settings.json to link to the first account, got %q (%v)", link, err)
	}
	backups, _ := filepath.Glob(filepath.Join(existingHome, "settings.json.bak-*"))
	if len(backups) != 1 {
		t.Fatalf("expected the account's own settings.json to be backed up, got %v", backups)
	}
	if raw, _ := os.ReadFile(backups[0]); string(raw) != `{"own":true}` {
		t.Fatalf("expected the backup to hold the account's own settings, got %q", raw)
	}
	if !strings.Contains(stdout, "已匯入「Claude · 2」") || !strings.Contains(stdout, "已備份到 ~/.claude-3/"+filepath.Base(backups[0])) {
		t.Fatalf("expected the import and the backup path to be reported, got: %s", stdout)
	}
	if _, err := os.Stat(launched); err == nil {
		t.Fatal("expected an existing directory not to launch the CLI")
	}
	if argv := callFile(t, calls, "argv-6"); !strings.Contains(argv, "--header=主選單 > 帳號設定\n") {
		t.Fatalf("expected to return to 帳號設定, got argv: %s", argv)
	}
}

func TestAddingAnExistingDirectoryCanKeepItsOwnSettings(t *testing.T) {
	home, registryPath, _, existingHome, launched := existingAccountHome(t)
	fakeFzf(t, home,
		key("accounts"), key("add"), key("claude"), key("existing|"+existingHome), typed(""), key("own"),
		cancel(), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	info, err := os.Lstat(filepath.Join(existingHome, "settings.json"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected the account to keep its own settings.json: %v %v", info, err)
	}
	r, err := registry.Load(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	account, err := registry.FindAccount(r, "claude-2")
	if err != nil || account.Home != existingHome {
		t.Fatalf("expected the directory to be registered as claude-2: %+v %v", account, err)
	}
	if _, err := os.Stat(launched); err == nil {
		t.Fatal("expected an existing directory not to launch the CLI")
	}
}

// setupHomes makes ~/.claude and ~/.claude-2, each already used and so
// holding a settings.json of its own, for the first-run import.
func setupHomes(t *testing.T) (home, registryPath, first, second string) {
	t.Helper()
	home = t.TempDir()
	runWithFakePath(t, home)
	first = filepath.Join(home, ".claude")
	second = filepath.Join(home, ".claude-2")
	for i, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(fmt.Sprintf(`{"n":%d}`, i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	return home, filepath.Join(home, "accounts.json"), first, second
}

// Homes imported on the first run were usually set up already, so the
// setup offers to share the first account's settings, backing up the rest.
func TestFirstRunOffersToShareTheImportedAccountsSettings(t *testing.T) {
	home, registryPath, first, second := setupHomes(t)
	calls := fakeFzf(t, home, key("import"), typed(""), key("import"), typed(""), key("share"), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	shareRows := strings.Split(strings.TrimSpace(callFile(t, calls, "rows-4")), "\n")
	if len(shareRows) != 2 || !strings.HasPrefix(shareRows[0], "own\t") {
		t.Fatalf("expected keeping each account's settings to come first, got %v", shareRows)
	}
	if argv := callFile(t, calls, "argv-4"); !strings.Contains(argv, "ESC 保留各自的設定") {
		t.Fatalf("expected ESC on the share step to say it keeps the settings, got argv: %s", argv)
	}
	link, err := os.Readlink(filepath.Join(second, "settings.json"))
	if err != nil || link != filepath.Join(first, "settings.json") {
		t.Fatalf("expected ~/.claude-2 to link to ~/.claude's settings.json, got %q (%v)", link, err)
	}
	if !strings.Contains(stdout, "已備份到 ~/.claude-2/settings.json.bak-") {
		t.Fatalf("expected the backup to be reported under ~, got: %s", stdout)
	}
}

// The registry is already saved when the share step opens, so ESC there
// keeps the settings and goes on to the root menu, not out of the setup.
func TestFirstRunEscOnTheShareStepKeepsTheSettingsAndOpensTheMenu(t *testing.T) {
	home, registryPath, _, second := setupHomes(t)
	calls := fakeFzf(t, home, key("import"), typed(""), key("import"), typed(""), cancel(), cancel())

	stdout, stderr, err := runMenu(t, registryPath, home, "")
	if err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if strings.Contains(stdout, "已取消初次設定") {
		t.Fatalf("expected ESC on the share step not to cancel the setup, got: %s", stdout)
	}
	if argv := callFile(t, calls, "argv-5"); !strings.Contains(argv, "--prompt=選擇功能：") {
		t.Fatalf("expected the root menu after the share step, got argv: %s", argv)
	}
	if info, err := os.Lstat(filepath.Join(second, "settings.json")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected ~/.claude-2 to keep its own settings.json: %v %v", info, err)
	}
	r, err := registry.Load(registryPath)
	if err != nil || len(r.Accounts) != 2 {
		t.Fatalf("expected both imported accounts to be saved: %+v %v", r.Accounts, err)
	}
}

// With one account per provider there is nothing to share between, so the
// setup goes straight to the root menu.
func TestFirstRunWithOneAccountPerProviderDoesNotAskAboutSharing(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	registryPath := filepath.Join(home, "accounts.json")
	calls := fakeFzf(t, home, key("import"), typed(""), key("import"), typed(""), cancel())

	if _, stderr, err := runMenu(t, registryPath, home, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if argv := callFile(t, calls, "argv-4"); !strings.Contains(argv, "--prompt=選擇功能：") {
		t.Fatalf("expected the root menu right after the import, got argv: %s", argv)
	}
}

// `ach h` runs from the command line, outside the menu, so its pickers do
// not claim a 主選單 that ESC would step back to.
func TestQuickHandoffPickersDoNotClaimTheMainMenu(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")
	calls := fakeFzf(t, home, key("codex-2"))
	r := registry.Registry{Accounts: []registry.Account{
		{ID: "codex-1", Provider: "codex", Number: 1, Home: filepath.Join(home, ".codex")},
		{ID: "codex-2", Provider: "codex", Number: 2, Home: filepath.Join(home, ".codex-2")},
	}}

	target, err := chooseCodexTarget(r, accountLabels(r))
	if err != nil || target != "codex-2" {
		t.Fatalf("expected codex-2 to be picked, got %q (%v)", target, err)
	}
	argv := callFile(t, calls, "argv-0")
	if !strings.Contains(argv, "--header=快速接手\n數字鍵直接選 · ESC 離開\n") {
		t.Fatalf("expected the ach h picker to say ESC leaves, got argv: %s", argv)
	}
	if strings.Contains(argv, "主選單") {
		t.Fatalf("expected no 主選單 in the ach h path bar, got argv: %s", argv)
	}
}

// handoffFixture registers one Claude and one Codex account under home and
// gives the Claude account one conversation in project.
func handoffFixture(t *testing.T, home string) (registryPath, project, sessionPath string) {
	t.Helper()
	project = filepath.Join(home, "project")
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	for _, dir := range []string{project, codexHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(claudeHome, "projects", session.ClaudeProjectID(resolvedProject))
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "aaaaaaaa-1111-4222-8333-44444444abcd"
	sessionPath = filepath.Join(sessionDir, id+".jsonl")
	content := fmt.Sprintf(`{"type":"user","sessionId":%q,"message":{"content":"continue this"}}`+"\n", id)
	if err := os.WriteFile(sessionPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	registryPath = filepath.Join(home, "accounts.json")
	writeRegistry(t, registryPath, claudeHome, codexHome)
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	return registryPath, project, sessionPath
}

// codexLoggedInAfterFirstCheck fakes a Codex CLI whose first login check
// fails and whose later ones pass, as when the user logs in from another
// terminal in between. It returns the file a launch writes its argv to.
func codexLoggedInAfterFirstCheck(t *testing.T, home string) string {
	t.Helper()
	launched := filepath.Join(home, "launched")
	writeScript(t, filepath.Join(home, "bin", "codex"), fmt.Sprintf(`#!/usr/bin/env bash
if [ "$1 $2" = 'login status' ]; then
  if [ -e %[1]q ]; then exit 0; fi
  : > %[1]q
  exit 1
fi
printf '%%s' "$*" > %[2]q
`, filepath.Join(home, "checked-once"), launched))
	return launched
}

const loggedOutCodex = "#!/usr/bin/env bash\nexit 1\n"

func TestHandoffToLoggedOutTargetReopensTheTargetPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, sessionPath := handoffFixture(t, home)
	launched := codexLoggedInAfterFirstCheck(t, home)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), key("codex-1"), key("codex-1"))

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("expected the menu to stay open after a logged-out target, got: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：無法確認「Codex」已登入。") {
		t.Fatalf("expected a reminder naming the logged-out target, got: %s", stdout)
	}
	if targetAgain := callFile(t, calls, "argv-4"); !strings.Contains(targetAgain, "--header=主選單 > 接手對話 > 來源帳號：Claude > 目標帳號") {
		t.Fatalf("expected the target picker to reopen, got argv: %s", targetAgain)
	}
	if _, err := os.Stat(launched); err != nil {
		t.Fatalf("expected the retry after logging in to launch the target: %v", err)
	}
}

func TestHandoffByTypedIDToLoggedOutTargetReopensTheTargetPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, _ := handoffFixture(t, home)
	launched := codexLoggedInAfterFirstCheck(t, home)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), typed("aaaaaaaa"), key("codex-1"), key("codex-1"))

	stdout, stderr, err := runMenu(t, registryPath, project, "")
	if err != nil {
		t.Fatalf("expected the menu to stay open after a logged-out target, got: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：無法確認「Codex」已登入。") {
		t.Fatalf("expected a reminder naming the logged-out target, got: %s", stdout)
	}
	if targetAgain := callFile(t, calls, "argv-4"); !strings.Contains(targetAgain, "--header=主選單 > 接手對話 > 來源帳號：Claude > 目標帳號") {
		t.Fatalf("expected the target picker to reopen, got argv: %s", targetAgain)
	}
	if _, err := os.Stat(launched); err != nil {
		t.Fatalf("expected the retry after logging in to launch the target: %v", err)
	}
}

func TestHandoffEscAfterLoggedOutTargetReturnsToSessionPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, sessionPath := handoffFixture(t, home)
	writeScript(t, filepath.Join(home, "bin", "codex"), loggedOutCodex)

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), key("codex-1"), cancel())

	if _, stderr, err := runMenu(t, registryPath, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}
	if sessionAgain := callFile(t, calls, "rows-5"); !strings.Contains(sessionAgain, "aaaaaaaa…abcd") {
		t.Fatalf("expected ESC at the reopened target picker to return to the session picker, got: %s", sessionAgain)
	}
}

func TestRegistryHandoffToLoggedOutTargetKeepsItsError(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, sessionPath := handoffFixture(t, home)
	writeScript(t, filepath.Join(home, "bin", "codex"), loggedOutCodex)

	err := RegistryHandoff(registryPath, "claude-1", "codex-1", sessionPath, project, false)
	if err == nil || err.Error() != "target account is not authenticated: codex-1" {
		t.Fatalf("expected the unchanged not-authenticated error, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(project, ".agent-handoffs")); statErr == nil {
		t.Fatal("expected no snapshot to be written for a logged-out target")
	}
}

func TestQuickHandoffToLoggedOutTargetFailsWithoutAPicker(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, _ := handoffFixture(t, home)
	writeScript(t, filepath.Join(home, "bin", "codex"), loggedOutCodex)
	calls := fakeFzf(t, home)

	_, stderr, err := runQuickHandoff(t, registryPath, "aaaaaaaa", project)
	if err == nil {
		t.Fatal("expected quick handoff to a logged-out target to exit non-zero")
	}
	if !strings.Contains(stderr, "target account is not authenticated: codex-1") {
		t.Fatalf("expected the unchanged not-authenticated error, got stderr: %s", stderr)
	}
	if _, statErr := os.Stat(filepath.Join(calls, "rows-0")); statErr == nil {
		t.Fatal("expected no picker to open")
	}
}

// usageFixture registers two Claude accounts and one Codex account under
// home, gives the first Claude account one conversation in project, and
// returns an empty usage directory for writeUsageSnapshot.
func usageFixture(t *testing.T, home string) (registryPath, project, usageDir, sessionPath string) {
	t.Helper()
	registryPath, project, sessionPath = handoffFixture(t, home)
	for _, dir := range []string{filepath.Join(home, ".claude-2"), filepath.Join(home, "usage")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeRegistryTwoClaudeAccounts(t, registryPath, filepath.Join(home, ".claude"), filepath.Join(home, ".claude-2"), filepath.Join(home, ".codex"))
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")
	return registryPath, project, filepath.Join(home, "usage"), sessionPath
}

// usageWindow is one window of a fixture snapshot, with times given
// relative to now.
type usageWindow struct {
	percentage int
	resetsIn   time.Duration
}

func writeUsageSnapshot(t *testing.T, usageDir, accountHome string, checkedAgo time.Duration, fiveHour, sevenDay usageWindow) {
	t.Helper()
	configDir, err := filepath.EvalSymlinks(accountHome)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	stamp := func(offset time.Duration) string { return now.Add(offset).UTC().Format(time.RFC3339) }
	content := fmt.Sprintf(`{
		"version": 1,
		"config_dir": %q,
		"checked_at": %q,
		"five_hour": {"used_percentage": %d, "resets_at": %q},
		"seven_day": {"used_percentage": %d, "resets_at": %q}
	}`, configDir, stamp(-checkedAgo), fiveHour.percentage, stamp(fiveHour.resetsIn), sevenDay.percentage, stamp(sevenDay.resetsIn))
	if err := os.WriteFile(filepath.Join(usageDir, filepath.Base(accountHome)+".json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFreshUsage(t *testing.T, usageDir, accountHome string) {
	t.Helper()
	writeUsageSnapshot(t, usageDir, accountHome, 10*time.Minute+30*time.Second,
		usageWindow{97, 3*time.Hour + 10*time.Minute}, usageWindow{61, 3*24*time.Hour + 2*time.Hour})
}

func TestChatAccountPickerShowsUsageBesideEachAccount(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, usageDir, _ := usageFixture(t, home)
	writeFreshUsage(t, usageDir, filepath.Join(home, ".claude"))
	writeUsageSnapshot(t, usageDir, filepath.Join(home, ".claude-2"), 3*24*time.Hour+time.Hour,
		usageWindow{88, -2 * 24 * time.Hour}, usageWindow{30, 2*24*time.Hour + 2*time.Hour})
	t.Setenv("COLUMNS", "120")

	calls := fakeFzf(t, home, key("chat"), cancel(), cancel())
	if _, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	wantRows := "claude-1\t1. Claude · 1  97%  3 小時後重置  61%  3 天後重置  10 分鐘前\n" +
		"claude-2\t2. Claude · 2  已重置" + strings.Repeat(" ", 13) + "30%  2 天後重置  3 天前\n" +
		"codex-1\t3. Codex" + strings.Repeat(" ", 7) + "不支援" + strings.Repeat(" ", 13) + "不支援" + strings.Repeat(" ", 11) + "–\n"
	if rows := callFile(t, calls, "rows-1"); rows != wantRows {
		t.Fatalf("account rows mismatch\ngot:\n%s\nwant:\n%s", rows, wantRows)
	}
	wantHeader := "--header=主選單 > 使用帳號對話\n" +
		"數字鍵直接選 · ESC 回上一層\n" +
		"   帳號" + strings.Repeat(" ", 8) + "5 小時" + strings.Repeat(" ", 13) + "7 天" + strings.Repeat(" ", 13) + "更新\n"
	if argv := callFile(t, calls, "argv-1"); !strings.Contains(argv, wantHeader) {
		t.Fatalf("expected the column titles under the key hint, got argv:\n%s", argv)
	}
}

func TestHandoffAccountPickersShowUsageAndKeepPlainLabelsInThePathBar(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, usageDir, sessionPath := usageFixture(t, home)
	writeFreshUsage(t, usageDir, filepath.Join(home, ".claude"))
	t.Setenv("COLUMNS", "120")

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), cancel(), cancel(), cancel(), cancel())
	if _, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	if sources := callFile(t, calls, "rows-1"); !strings.Contains(sources, "claude-1\t1. Claude · 1  97%  3 小時後重置  61%  3 天後重置  10 分鐘前\n") {
		t.Fatalf("expected usage beside the source accounts, got:\n%s", sources)
	}
	wantTargets := "claude-2\t1. Claude · 2  –" + strings.Repeat(" ", 7) + "–" + strings.Repeat(" ", 7) + "沒有資料\n" +
		"codex-1\t2. Codex" + strings.Repeat(" ", 7) + "不支援  不支援  –\n"
	if targets := callFile(t, calls, "rows-3"); targets != wantTargets {
		t.Fatalf("target rows mismatch\ngot:\n%s\nwant:\n%s", targets, wantTargets)
	}
	wantHeader := "--header=主選單 > 接手對話 > 來源帳號：Claude · 1 > 目標帳號\n" +
		"數字鍵直接選 · ESC 回上一層\n" +
		"   帳號" + strings.Repeat(" ", 8) + "5 小時  7 天    更新\n"
	if argv := callFile(t, calls, "argv-3"); !strings.Contains(argv, wantHeader) {
		t.Fatalf("expected a plain source label in the path bar and the column titles below, got argv:\n%s", argv)
	}
}

func TestAccountPickerDropsResetTimesInANarrowTerminal(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, usageDir, _ := usageFixture(t, home)
	writeFreshUsage(t, usageDir, filepath.Join(home, ".claude"))
	t.Setenv("COLUMNS", "60")

	calls := fakeFzf(t, home, key("chat"), cancel(), cancel())
	if _, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	wantRows := "claude-1\t1. Claude · 1  97%     61%     10 分鐘前\n" +
		"claude-2\t2. Claude · 2  –" + strings.Repeat(" ", 7) + "–" + strings.Repeat(" ", 7) + "沒有資料\n" +
		"codex-1\t3. Codex" + strings.Repeat(" ", 7) + "不支援  不支援  –\n"
	if rows := callFile(t, calls, "rows-1"); rows != wantRows {
		t.Fatalf("account rows mismatch\ngot:\n%s\nwant:\n%s", rows, wantRows)
	}
}

func TestAccountPickerShowsOnlyLabelsWhenUsageDoesNotFit(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, usageDir, _ := usageFixture(t, home)
	writeFreshUsage(t, usageDir, filepath.Join(home, ".claude"))
	t.Setenv("COLUMNS", "30")

	calls := fakeFzf(t, home, key("chat"), cancel(), cancel())
	if _, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	wantRows := "claude-1\t1. Claude · 1\nclaude-2\t2. Claude · 2\ncodex-1\t3. Codex\n"
	if rows := callFile(t, calls, "rows-1"); rows != wantRows {
		t.Fatalf("account rows mismatch\ngot:\n%s\nwant:\n%s", rows, wantRows)
	}
	if argv := callFile(t, calls, "argv-1"); strings.Contains(argv, "帳號  ") {
		t.Fatalf("expected no column titles without the columns, got argv:\n%s", argv)
	}
}

func TestTargetPickerWithOnlyCodexAccountsShowsNoUsageColumns(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	registryPath, project, sessionPath := handoffFixture(t, home)
	writeScript(t, filepath.Join(home, "bin", "codex"), "#!/usr/bin/env bash\nexit 0\n")
	usageDir := filepath.Join(home, "usage")
	if err := os.MkdirAll(usageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFreshUsage(t, usageDir, filepath.Join(home, ".claude"))
	t.Setenv("COLUMNS", "120")

	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(sessionPath), cancel(), cancel(), cancel(), cancel())
	if _, stderr, err := runMenuWithUsageDir(t, registryPath, usageDir, project, ""); err != nil {
		t.Fatalf("menu run failed: %v\nstderr: %s", err, stderr)
	}

	if targets := callFile(t, calls, "rows-3"); targets != "codex-1\t1. Codex\n" {
		t.Fatalf("expected a plain Codex target row, got:\n%s", targets)
	}
	if argv := callFile(t, calls, "argv-3"); strings.Contains(argv, "5 小時") {
		t.Fatalf("expected no column titles for Codex-only targets, got argv:\n%s", argv)
	}
}

func TestHandoffLaunchesWithCheckpointAndTail(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(home, ".claude")
	codexHome := filepath.Join(home, ".codex")
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(claudeHome, "projects", session.ClaudeProjectID(resolvedProject))
	os.MkdirAll(sessionDir, 0o755)
	os.MkdirAll(codexHome, 0o755)
	id := "aaaaaaaa-1111-4222-8333-44444444abcd"
	source := filepath.Join(sessionDir, id+".jsonl")
	orig := fmt.Sprintf("{\"type\":\"user\",\"sessionId\":%q,\"message\":{\"content\":\"old task\"}}\n", id)
	if err := os.WriteFile(source, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(home, "accounts.json")
	writeRegistry(t, reg, claudeHome, codexHome)
	a, err := handoff.CaptureAnchor(source, "claude", id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(home, "anchor.json")
	summary := filepath.Join(home, "summary.md")
	if err := os.WriteFile(anchor, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(summary, []byte("Continue old task"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := handoff.SaveCheckpoint(handoff.CheckpointDir(reg), anchor, summary); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte(orig+"{\"type\":\"user\",\"message\":{\"content\":\"new decision\"}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeFzf(t, home, key("handoff"), key("claude-1"), row(source), key("codex-1"))
	launched := filepath.Join(home, "launched")
	writeScript(t, filepath.Join(home, "bin", "codex"), fmt.Sprintf("#!/usr/bin/env bash\nif [ \"$1 $2\" = 'login status' ]; then exit 0; fi\nprintf '%%s|%%s' \"$CODEX_HOME\" \"$*\" > %q\n", launched))
	writeScript(t, filepath.Join(home, "bin", "claude"), "#!/usr/bin/env bash\nexit 0\n")
	_, stderr, err := runMenu(t, reg, project, "")
	if err != nil {
		t.Fatalf("menu run failed: %v: %s", err, stderr)
	}
	b, err := os.ReadFile(launched)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "checkpoint.md") || !strings.Contains(string(b), "delta.md") || strings.Contains(string(b), "transcript.md") {
		t.Fatalf("wrong handoff prompt: %q", b)
	}
	files, err := filepath.Glob(filepath.Join(project, ".agent-handoffs", "*", "delta.md"))
	if err != nil || len(files) != 1 {
		t.Fatal("missing delta")
	}
	delta, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(delta), "new decision") || strings.Contains(string(delta), "old task") {
		t.Fatalf("unexpected delta: %q %v", delta, err)
	}
}

func TestHandoffLoginRetryPreservesCheckpointAndTail(t *testing.T) {
	home := t.TempDir()
	runWithFakePath(t, home)
	reg, project, source := handoffFixture(t, home)
	id := strings.TrimSuffix(filepath.Base(source), ".jsonl")
	a, err := handoff.CaptureAnchor(source, "claude", id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(home, "anchor.json")
	summary := filepath.Join(home, "summary.md")
	if err := os.WriteFile(anchor, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(summary, []byte("Continue the previous task"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := handoff.SaveCheckpoint(handoff.CheckpointDir(reg), anchor, summary); err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	wantSource := append(orig, []byte("{\"type\":\"user\",\"message\":{\"content\":\"new decision\"}}\n")...)
	if err := os.WriteFile(source, wantSource, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := fakeFzf(t, home, key("handoff"), key("claude-1"), row(source), key("codex-1"), key("codex-1"))
	launched := filepath.Join(home, "launched")
	checks := filepath.Join(home, "checks")
	launches := filepath.Join(home, "launches")
	artifactDir := filepath.Join(project, ".agent-handoffs")
	// At the second login check, neither an artifact nor a launch may
	// exist yet: the failed attempt must leave the source untouched.
	writeScript(t, filepath.Join(home, "bin", "codex"), fmt.Sprintf(`#!/usr/bin/env bash
if [ "$1 $2" = 'login status' ]; then
  if [ -e %[1]q ]; then
    printf 'second\n' >> %[1]q
    if [ -e %[2]q ] || [ -e %[3]q ]; then
      printf 'premature handoff\n' > %[4]q
      exit 1
    fi
    exit 0
  fi
  printf 'first\n' > %[1]q
  exit 1
fi
printf 'launch\n' >> %[4]q
printf '%%s' "$*" > %[3]q
`, checks, artifactDir, launched, launches))
	stdout, stderr, err := runMenu(t, reg, project, "")
	if err != nil {
		t.Fatalf("menu run failed after login retry: %v: %s", err, stderr)
	}
	if !strings.Contains(stdout, "提醒：無法確認「Codex」已登入。") {
		t.Fatalf("missing login reminder: %s", stdout)
	}
	if targetAgain := callFile(t, calls, "argv-4"); !strings.Contains(targetAgain, "--header=主選單 > 接手對話 > 來源帳號：Claude > 目標帳號") {
		t.Fatalf("expected target picker to reopen: %s", targetAgain)
	}
	if b, err := os.ReadFile(checks); err != nil || string(b) != "first\nsecond\n" {
		t.Fatalf("unexpected login checks: %q %v", b, err)
	}
	if b, err := os.ReadFile(launches); err != nil || string(b) != "launch\n" {
		t.Fatalf("expected exactly one launch after login: %q %v", b, err)
	}
	prompt, err := os.ReadFile(launched)
	if err != nil || !strings.Contains(string(prompt), "checkpoint.md") || !strings.Contains(string(prompt), "delta.md") || strings.Contains(string(prompt), "transcript.md") {
		t.Fatalf("wrong continuation prompt: %q %v", prompt, err)
	}
	entries, err := os.ReadDir(artifactDir)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts []string
	for _, entry := range entries {
		if entry.IsDir() {
			artifacts = append(artifacts, entry.Name())
		}
	}
	if len(artifacts) != 1 {
		t.Fatalf("expected exactly one artifact: %v", artifacts)
	}
	delta, err := os.ReadFile(filepath.Join(artifactDir, artifacts[0], "delta.md"))
	if err != nil || !strings.Contains(string(delta), "new decision") || strings.Contains(string(delta), "continue this") {
		t.Fatalf("unexpected delta: %q %v", delta, err)
	}
	gotSource, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(gotSource, wantSource) {
		t.Fatalf("source changed: %v", err)
	}
}
