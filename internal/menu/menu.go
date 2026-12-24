// Package menu drives the interactive fzf-based flows: the top-level
// function picker, account settings, and the handoff wizard.
package menu

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tsai41/agent-conversation-handoff/internal/handoff"
	"github.com/tsai41/agent-conversation-handoff/internal/provider"
	"github.com/tsai41/agent-conversation-handoff/internal/registry"
	"github.com/tsai41/agent-conversation-handoff/internal/session"
	"github.com/tsai41/agent-conversation-handoff/internal/usage"
)

type kv struct{ Key, Label string }

// errCancelled marks a picker the user backed out of (ESC / CTRL-C) rather
// than one that failed. It propagates uncaught to Run, which restarts at
// the function level; Run's own root picker instead returns nil, so
// backing out of the root menu exits the program cleanly instead of
// erroring out.
var errCancelled = errors.New("selection cancelled")

// errNoMatch marks a typed conversation id that matched nothing. It is a
// typo to retry, so the picker it came from reopens instead of the run
// ending.
var errNoMatch = errors.New("no conversation matches id")

// noMatchError is errNoMatch with the id that was typed, and the accounts
// that could not be searched, so the menu can say both in its own words.
type noMatchError struct {
	id         string
	unsearched []string
}

func (e *noMatchError) Error() string {
	if len(e.unsearched) > 0 {
		return fmt.Sprintf("no conversation matches id %s; some accounts could not be searched (%s)", e.id, strings.Join(e.unsearched, "; "))
	}
	return fmt.Sprintf("no conversation matches id: %s", e.id)
}

func (e *noMatchError) Is(target error) bool { return target == errNoMatch }

// targetAuthError is a handoff target that did not pass its login check.
// The menu reopens the target picker on it, since logging in or picking
// another account fixes it; the commands that take the target as an
// argument exit with its message.
type targetAuthError struct {
	accountID string
	label     string
}

func (e *targetAuthError) Error() string {
	return fmt.Sprintf("target account is not authenticated: %s", e.accountID)
}

// warn reports a failed action the user can correct and retry from the same
// menu, which stays open.
func warn(err error) {
	if errors.Is(err, session.ErrIDTooShort) {
		fmt.Printf("提醒：對話 ID 至少要輸入 %d 個字元。\n", session.MinIDFragment)
		return
	}
	var noMatch *noMatchError
	if errors.As(err, &noMatch) {
		msg := fmt.Sprintf("找不到 ID 為「%s」的對話", noMatch.id)
		if len(noMatch.unsearched) > 0 {
			msg += fmt.Sprintf("（無法搜尋：%s）", strings.Join(noMatch.unsearched, "；"))
		}
		fmt.Printf("提醒：%s。\n", msg)
		return
	}
	var unauthenticated *targetAuthError
	if errors.As(err, &unauthenticated) {
		fmt.Printf("提醒：無法確認「%s」已登入。登入後再選一次，或改選其他帳號。\n", unauthenticated.label)
		return
	}
	fmt.Printf("提醒：%v\n", err)
}

// Breadcrumb segments for the levels below the root. Each level is named
// once here so the path bar cannot drift from the menu row leading to it.
const (
	rootCrumb     = "主選單"
	crumbChat     = "使用帳號對話"
	crumbHandoff  = "接手對話"
	crumbSource   = "來源帳號"
	crumbSession  = "來源對話"
	crumbTarget   = "目標帳號"
	crumbAccounts = "帳號設定"
	crumbSetup    = "初次設定"
	// crumbSetupShare is the one step of 初次設定 that runs after the
	// registry is saved, so ESC there keeps the settings instead of
	// cancelling the setup.
	crumbSetupShare = "共用設定"
	// quickRoot heads the pickers of `ach h`, which runs outside the menu:
	// there is no 主選單 to step back to.
	quickRoot  = "快速接手"
	crumbUsage = "查看用量"
)

func breadcrumb(segments ...string) string {
	return strings.Join(append([]string{rootCrumb}, segments...), " > ")
}

// displayPath shortens a path under $HOME to ~/... for the screen only;
// the registry always keeps the full path.
func displayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(os.PathSeparator)); ok {
		return "~/" + rest
	}
	return path
}

func sourceAccountCrumb(label string) string {
	return "來源帳號：" + label
}

// sessionListCrumb appends what the conversation picker below it holds.
// That a typed id still works is the key hint's job, on its own line.
func sessionListCrumb(crumbs string, listing session.CandidateList, err error) string {
	switch {
	case errors.Is(err, session.ErrNoSessions), err == nil && listing.Total == 0:
		return crumbs + "（目前專案沒有對話）"
	case err != nil:
		return fmt.Sprintf("%s（無法讀取對話：%v）", crumbs, err)
	case listing.Total > len(listing.Candidates):
		return fmt.Sprintf("%s（%d 筆，顯示最新 %d 筆）", crumbs, listing.Total, len(listing.Candidates))
	default:
		return fmt.Sprintf("%s（%d 筆）", crumbs, listing.Total)
	}
}

// showCrumbs prints the path bar above a non-picker screen whose explanatory
// text is intentionally kept in terminal scrollback.
func showCrumbs(crumbs string) {
	if crumbs != "" {
		fmt.Println(crumbs)
	}
}

// labelOf is how a chosen row becomes the next breadcrumb segment: the
// label the user just read is the name of the level they are entering.
func labelOf(candidates []kv, key string) string {
	for _, c := range candidates {
		if c.Key == key {
			return c.Label
		}
	}
	return key
}

// fzfArgs is the argv every picker shares. The layout is pinned rather than
// left to FZF_DEFAULT_OPTS: without --layout=reverse the list runs bottom-up
// and the path bar sits between it and the prompt. Options passed here
// override only these settings; the user's colours and pointer still apply.
//
// The header is the path bar with a key hint on its own line below it, so
// a path bar cut at the terminal width never takes the hint with it.
func fzfArgs(crumbs, hint, prompt string, extra ...string) []string {
	args := []string{"--height=~15", "--border=none", "--layout=reverse", "--prompt=" + prompt}
	header := crumbs
	if hint != "" {
		if header != "" {
			header += "\n"
		}
		header += hint
	}
	if header != "" {
		args = append(args, "--header="+header)
	}
	return append(args, extra...)
}

// Key hints shown under the path bar.
const (
	hintDigits     = "數字鍵直接選"
	hintSearchOrID = "打字搜尋，或直接輸入對話 ID"
	hintSearch     = "打字搜尋"
	hintTextInput  = "Enter 確認 · ESC 取消"
)

// escHint says what ESC does at the level crumbs names: it leaves the
// program at the root, abandons first-run setup there, and steps back one
// level everywhere else.
func escHint(crumbs string) string {
	switch {
	case crumbs == breadcrumb(), strings.HasPrefix(crumbs, quickRoot):
		return "ESC 離開"
	case crumbs == breadcrumb(crumbSetup, crumbSetupShare):
		return "ESC 保留各自的設定"
	case strings.HasPrefix(crumbs, breadcrumb(crumbSetup)):
		return "ESC 取消初次設定"
	default:
		return "ESC 回上一層"
	}
}

// pickKey runs fzf over candidates ("key\tlabel" rows, label-only visible)
// and returns the chosen key. When numbered is true, candidates are
// prefixed "1. ", "2. ", ... and fzf is given digit-key shortcuts
// (pos(N)+accept) so a single keypress selects and accepts, up to 9 items.
func pickKey(candidates []kv, crumbs, prompt string, numbered bool) (string, error) {
	return pickKeyUnderTitles(candidates, "", crumbs, prompt, numbered)
}

// pickKeyUnderTitles is pickKey with a line of column titles as the last
// header line, directly above the rows whose labels carry those columns.
func pickKeyUnderTitles(candidates []kv, titles, crumbs, prompt string, numbered bool) (string, error) {
	if _, err := exec.LookPath("fzf"); err != nil {
		return "", fmt.Errorf("fzf is required")
	}
	if numbered {
		numberedCandidates := make([]kv, len(candidates))
		for i, c := range candidates {
			numberedCandidates[i] = kv{c.Key, fmt.Sprintf("%d. %s", i+1, c.Label)}
		}
		candidates = numberedCandidates
	}
	var rows strings.Builder
	for _, c := range candidates {
		rows.WriteString(c.Key)
		rows.WriteByte('\t')
		rows.WriteString(c.Label)
		rows.WriteByte('\n')
	}
	hint := escHint(crumbs)
	if numbered {
		hint = hintDigits + " · " + hint
	}
	if titles != "" {
		hint += "\n" + titles
	}
	args := fzfArgs(crumbs, hint, prompt, "--with-nth=2..", "--delimiter=\t")
	if numbered {
		shortcuts := len(candidates)
		if shortcuts > 9 {
			shortcuts = 9
		}
		var binds []string
		for n := 1; n <= shortcuts; n++ {
			binds = append(binds, fmt.Sprintf("%d:pos(%d)+accept", n, n))
		}
		args = append(args, "--bind="+strings.Join(binds, ","))
	}
	cmd := exec.Command("fzf", args...)
	cmd.Stdin = strings.NewReader(rows.String())
	out, err := cmd.Output()
	if err != nil {
		return "", errCancelled
	}
	selected := strings.SplitN(strings.TrimSpace(string(out)), "\t", 2)[0]
	if selected == "" {
		return "", errCancelled
	}
	return selected, nil
}

// pickSession runs fzf over conversation rows and returns the chosen path
// alongside whatever was typed into the search box. fzf gets --print-query
// so a conversation id typed there is usable even when it matches no listed
// row: the picker lists only the current project's newest conversations, so
// an id the user already knows is regularly absent from it. Such an id
// comes back as the query, with an empty path.
func pickSession(candidates []session.Candidate, crumbs, prompt string) (string, string, error) {
	return pickSessionHinted(candidates, crumbs, hintSearchOrID+" · "+escHint(crumbs), prompt)
}

func pickSessionHinted(candidates []session.Candidate, crumbs, hint, prompt string) (string, string, error) {
	if _, err := exec.LookPath("fzf"); err != nil {
		return "", "", fmt.Errorf("fzf is required")
	}
	var rows strings.Builder
	for _, c := range candidates {
		rows.WriteString(c.Path)
		rows.WriteByte('\t')
		rows.WriteString(c.Description)
		rows.WriteByte('\n')
	}
	args := fzfArgs(crumbs, hint, prompt, "--with-nth=2..", "--delimiter=\t", "--print-query")
	cmd := exec.Command("fzf", args...)
	cmd.Stdin = strings.NewReader(rows.String())
	out, err := cmd.Output()
	if err != nil {
		// Exit code 1 is "no match", which is the whole point of
		// --print-query here: the query is still on stdout and is the id
		// the user typed. Anything else (130 for ESC, 2 for a real
		// failure) is a cancellation.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return "", "", errCancelled
		}
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	query := strings.TrimSpace(lines[0])
	selected := ""
	if len(lines) > 1 {
		selected = strings.SplitN(strings.TrimSpace(lines[1]), "\t", 2)[0]
	}
	if selected == "" && query == "" {
		return "", "", errCancelled
	}
	return selected, query, nil
}

// pickSessionRow is pickSession for the pickers where only a listed row
// means anything -- disambiguating an id that already matched several
// conversations, where whatever was typed is not another id to go look up.
func pickSessionRow(candidates []session.Candidate, crumbs, prompt string) (string, error) {
	path, _, err := pickSessionHinted(candidates, crumbs, hintSearch+" · "+escHint(crumbs), prompt)
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", errCancelled
	}
	return path, nil
}

// readLine takes free-text input through fzf's search box so ESC cancels the
// same way it does in every other picker. fzf runs over an empty candidate list
// with --print-query: exit 1 ("no match") still carries the typed query on
// stdout, including an empty one when Enter is pressed on a blank prompt (how
// 留空即清除 clears a value). Any other exit is a real cancellation.
func readLine(crumbs, prompt string) (string, error) {
	if _, err := exec.LookPath("fzf"); err != nil {
		return "", fmt.Errorf("fzf is required")
	}
	// No match count or separator: over an empty list they read as "the
	// search found nothing" rather than "type here".
	args := fzfArgs(crumbs, hintTextInput, prompt, "--print-query", "--info=hidden", "--no-separator")
	cmd := exec.Command("fzf", args...)
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return "", errCancelled
		}
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	return strings.TrimSpace(lines[0]), nil
}

func readOptionalAlias(crumbs, prompt string) (string, error) {
	if prompt == "" {
		prompt = "alias（選填）："
	}
	return readLine(crumbs, prompt)
}

func providerCommand(providerName string) string {
	if providerName == "codex" {
		return "codex"
	}
	return "claude"
}

func cliInstalled(account registry.Account) bool {
	_, err := exec.LookPath(providerCommand(account.Provider))
	return err == nil
}

func sessionsForAccount(account registry.Account, project string) (session.CandidateList, error) {
	if account.Provider == "claude" {
		return session.ClaudeCandidateList(account.Home, project)
	}
	return session.CodexCandidateList(account.Home, project)
}

func accountLabels(r registry.Registry) map[string]string {
	labels := map[string]string{}
	for _, row := range registry.Rows(r) {
		labels[row.ID] = row.Label
	}
	return labels
}

// pickerSideCols is the width fzf takes beside a numbered row: the pointer
// gutter, the "N. " prefix and the scrollbar column.
const pickerSideCols = 6

// withUsage appends each account's usage to its label, in the columns and
// words of 查看用量, so an account can be chosen by what it has left. It
// returns the column titles to show above the rows. Order and keys are
// untouched. The labels come back as they were, with no titles, when no
// candidate is a Claude account or the columns do not fit the terminal.
func withUsage(r registry.Registry, usageDir string, candidates []kv) (rows []kv, titles string) {
	claudeIDs := map[string]bool{}
	for _, account := range r.Accounts {
		claudeIDs[account.ID] = account.Provider == "claude"
	}
	if !slices.ContainsFunc(candidates, func(c kv) bool { return claudeIDs[c.Key] }) {
		return candidates, ""
	}
	// An unreadable directory reads as no data here; 查看用量 says why.
	snapshots, _ := usage.LoadDir(usageDir)
	byID := map[string]usage.Row{}
	for _, row := range usage.BuildRows(r, usage.MatchLatest(r.Accounts, snapshots), time.Now()) {
		byID[row.ID] = row
	}
	cells := make([]usage.Row, len(candidates))
	for i, c := range candidates {
		cells[i] = byID[c.Key]
		// The picker label already says an account is archived.
		cells[i].Label, cells[i].Archived = c.Label, false
	}
	header, lines, fits := usage.TableLines(cells, terminalWidth()-pickerSideCols)
	if !fits {
		return candidates, ""
	}
	rows = make([]kv, len(candidates))
	for i, c := range candidates {
		rows[i] = kv{c.Key, lines[i]}
	}
	return rows, strings.Repeat(" ", len("1. ")) + header
}

// pickAccount is the numbered account picker of the chat and handoff flows,
// where the choice depends on which account still has quota.
func pickAccount(r registry.Registry, usageDir string, candidates []kv, crumbs, prompt string) (string, error) {
	rows, titles := withUsage(r, usageDir, candidates)
	return pickKeyUnderTitles(rows, titles, crumbs, prompt, true)
}

// RegistryHandoff verifies source != target and target is authenticated,
// snapshots the source session into project, and (if launch) execs into
// the target account pointed at the new artifact.
func RegistryHandoff(registryPath, sourceID, targetID, sessionPath, project string, launch bool) error {
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	source, err := registry.FindAccount(r, sourceID)
	if err != nil {
		return err
	}
	target, err := registry.FindAccount(r, targetID)
	if err != nil {
		return err
	}
	if sourceID == targetID {
		return fmt.Errorf("source and target accounts must be different")
	}
	authenticated, err := provider.CachedAuthStatus(registryPath, target, func() {
		fmt.Println("驗證目標帳號登入狀態...")
	})
	if err != nil || !authenticated {
		return &targetAuthError{accountID: targetID, label: accountLabels(r)[targetID]}
	}
	artifact, err := handoff.Create(sessionPath, project, source.Provider)
	if err != nil {
		return err
	}
	fmt.Println(artifact)
	if launch {
		prompt := fmt.Sprintf(
			"Read %s first. Use %s for complete history, then continue the user's work in this project.",
			filepath.Join(artifact, "transcript.md"), filepath.Join(artifact, "source.jsonl"),
		)
		return provider.Launch(target, prompt)
	}
	return nil
}

// chooseSourceAccount is the second level of the handoff flow. Every
// registered account is offered whether or not its CLI is installed:
// handing a conversation off only reads the source account's files, and an
// id typed at the next level can turn out to belong to any account anyway.
func chooseSourceAccount(r registry.Registry, labels map[string]string, usageDir string) (string, error) {
	rows := registry.Rows(r)
	candidates := make([]kv, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, kv{row.ID, labels[row.ID]})
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no account is registered")
	}
	return pickAccount(r, usageDir, candidates, breadcrumb(crumbHandoff, crumbSource), "選擇來源帳號：")
}

// interactiveRegistryHandoff is a three-step wizard (source agent ->
// conversation -> target agent). Backing out of a step returns to the step
// before it rather than the whole flow, except at the first step: ESC
// there is the flow's own cancellation, propagated to the caller. A target
// that fails its login check reopens the target step.
func interactiveRegistryHandoff(registryPath, project, usageDir string) error {
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	labels := accountLabels(r)

	const (
		stepSource = iota
		stepSession
		stepTarget
	)
	step := stepSource
	var sourceID string
	var listing session.CandidateList
	var listErr error
	var sourceCrumb, sessionPath, typed string

	for {
		switch step {
		case stepSource:
			sourceID, err = chooseSourceAccount(r, labels, usageDir)
			if err != nil {
				return err
			}
			source, err := registry.FindAccount(r, sourceID)
			if err != nil {
				return err
			}
			// A source account whose conversations cannot be listed is not a
			// dead end: a typed id still reaches every account.
			listing, listErr = sessionsForAccount(source, project)
			if listErr != nil {
				listing = session.CandidateList{}
			}
			sourceCrumb = sourceAccountCrumb(labels[sourceID])
			step = stepSession

		case stepSession:
			crumbs := sessionListCrumb(breadcrumb(crumbHandoff, sourceCrumb, crumbSession), listing, listErr)
			sessionPath, typed, err = pickSession(listing.Candidates, crumbs, "搜尋或輸入對話 ID：")
			if err != nil {
				if errors.Is(err, errCancelled) {
					step = stepSource
					continue
				}
				return err
			}
			if sessionPath == "" {
				if err := manualIDHandoff(registryPath, r, labels, typed, project, usageDir); err != nil {
					if errors.Is(err, errNoMatch) || errors.Is(err, session.ErrIDTooShort) {
						warn(err)
						continue
					}
					if errors.Is(err, errCancelled) {
						continue
					}
					return err
				}
				return nil
			}
			step = stepTarget

		case stepTarget:
			targetID, err := chooseTargetExcluding(r, labels, sourceID, breadcrumb(crumbHandoff, sourceCrumb, crumbTarget), usageDir)
			if err != nil {
				if errors.Is(err, errCancelled) {
					step = stepSession
					continue
				}
				return err
			}
			err = RegistryHandoff(registryPath, sourceID, targetID, sessionPath, project, true)
			var unauthenticated *targetAuthError
			if errors.As(err, &unauthenticated) {
				warn(err)
				continue
			}
			return err
		}
	}
}

// QuickHandoff finds a Claude conversation by id fragment and hands it to a
// Codex account. When exactly one Codex account is available, no picker is
// opened; multiple Codex accounts are resolved with one target picker.
func QuickHandoff(registryPath, fragment, project string) error {
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	labels := accountLabels(r)

	targetID, err := chooseCodexTarget(r, labels)
	if err != nil {
		return err
	}

	type hit struct {
		accountID string
		match     session.Match
	}
	var hits []hit
	for _, account := range registry.DisplayOrder(r) {
		if account.Provider != "claude" {
			continue
		}
		matches, findErr := session.FindClaudeByID(account.Home, fragment)
		if findErr != nil {
			continue
		}
		for _, match := range matches {
			hits = append(hits, hit{account.ID, match})
		}
	}
	if len(hits) == 0 {
		return fmt.Errorf("no Claude conversation matches id: %s", fragment)
	}

	chosen := hits[0]
	if len(hits) > 1 {
		byPath := map[string]hit{}
		candidates := make([]session.Candidate, len(hits))
		for i, h := range hits {
			candidates[i] = session.Candidate{
				Path:        h.match.Path,
				Description: fmt.Sprintf("%s  %s  %s", labels[h.accountID], h.match.Description, h.match.CWD),
			}
			byPath[h.match.Path] = h
		}
		path, pickErr := pickSessionRow(candidates, quickRoot, "多筆符合，選擇要接手的對話：")
		if pickErr != nil {
			return pickErr
		}
		chosen = byPath[path]
	}

	return finishManualHandoff(registryPath, chosen.accountID, targetID, labels, chosen.match, project)
}

func chooseCodexTarget(r registry.Registry, labels map[string]string) (string, error) {
	var candidates []kv
	for _, account := range registry.DisplayOrder(r) {
		if account.Provider == "codex" && cliInstalled(account) {
			candidates = append(candidates, kv{account.ID, labels[account.ID]})
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no different target account is available")
	}
	if len(candidates) == 1 {
		return candidates[0].Key, nil
	}
	return pickKey(candidates, quickRoot, "選擇目標 Codex 帳號：", true)
}

// manualIDHandoff resolves a conversation id typed by the user against every
// registered account, so the source account comes from wherever the id was
// actually found rather than from the source account picked beforehand.
func manualIDHandoff(registryPath string, r registry.Registry, labels map[string]string, fragment, project, usageDir string) error {
	if fragment == "" {
		return fmt.Errorf("no conversation id entered")
	}

	type hit struct {
		accountID string
		match     session.Match
	}
	var hits []hit
	var lookupErrors []string
	for _, account := range registry.DisplayOrder(r) {
		var matches []session.Match
		var err error
		if account.Provider == "claude" {
			matches, err = session.FindClaudeByID(account.Home, fragment)
		} else {
			matches, err = session.FindCodexByID(account.Home, fragment)
		}
		if errors.Is(err, session.ErrIDTooShort) {
			return err
		}
		if err != nil {
			// Keep searching the other accounts, but remember why this one
			// produced nothing: "not found" and "could not look" must not
			// reach the user as the same message.
			lookupErrors = append(lookupErrors, fmt.Sprintf("%s：%s", labels[account.ID], err))
			continue
		}
		for _, match := range matches {
			hits = append(hits, hit{account.ID, match})
		}
	}
	if len(hits) == 0 {
		if len(lookupErrors) > 0 {
			return &noMatchError{id: fragment, unsearched: lookupErrors}
		}
		return &noMatchError{id: fragment}
	}

	chosen := hits[0]
	if len(hits) > 1 {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].match.StartTime.After(hits[j].match.StartTime) })
		byPath := map[string]hit{}
		candidates := make([]session.Candidate, len(hits))
		for i, h := range hits {
			candidates[i] = session.Candidate{Path: h.match.Path, Description: fmt.Sprintf("%s  %s  %s", labels[h.accountID], h.match.Description, h.match.CWD)}
			byPath[h.match.Path] = h
		}
		path, err := pickSessionRow(candidates, breadcrumb(crumbHandoff), "多筆符合，選擇要接手的對話：")
		if err != nil {
			return err
		}
		chosen = byPath[path]
	}

	sourceID := chosen.accountID
	for {
		targetID, err := chooseTargetExcluding(r, labels, sourceID, breadcrumb(crumbHandoff, sourceAccountCrumb(labels[sourceID]), crumbTarget), usageDir)
		if err != nil {
			return err
		}
		err = finishManualHandoff(registryPath, sourceID, targetID, labels, chosen.match, project)
		var unauthenticated *targetAuthError
		if errors.As(err, &unauthenticated) {
			warn(err)
			continue
		}
		return err
	}
}

func finishManualHandoff(registryPath, sourceID, targetID string, labels map[string]string, match session.Match, project string) error {
	// The direction picked before the id was typed may not be the direction
	// being used: the source account is wherever the id turned up.
	fmt.Printf("接手方向：「%s」→「%s」\n", labels[sourceID], labels[targetID])
	if match.CWD != "" {
		if resolved := resolvePath(project); match.CWD != resolved {
			fmt.Printf("注意：這個對話原本在 %s 進行，對話快照會建立在 %s。\n", match.CWD, resolved)
		}
	}
	return RegistryHandoff(registryPath, sourceID, targetID, match.Path, project, true)
}

// resolvePath follows symlinks so a project reached through one isn't
// reported as a different project than the cwd the provider recorded.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

func chooseTargetExcluding(r registry.Registry, labels map[string]string, sourceID, crumbs, usageDir string) (string, error) {
	var candidates []kv
	for _, account := range registry.DisplayOrder(r) {
		if account.ID == sourceID || !cliInstalled(account) {
			continue
		}
		candidates = append(candidates, kv{account.ID, labels[account.ID]})
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no different target account is available")
	}
	return pickAccount(r, usageDir, candidates, crumbs, "選擇目標帳號：")
}

func bootstrapRegistry(registryPath string) error {
	candidates, err := registry.Discover(registryPath)
	if err != nil {
		return err
	}
	crumbs := breadcrumb(crumbSetup)
	r := registry.Empty()
	for _, candidate := range candidates {
		providerName := registry.ProviderNames[candidate.Provider]
		choice, err := pickKey([]kv{
			{"import", fmt.Sprintf("匯入 %s：%s", providerName, displayPath(candidate.Home))},
			{"skip", "略過這個目錄"},
		}, crumbs, "偵測到既有帳號目錄：", true)
		if err != nil {
			return err
		}
		if choice == "import" {
			alias, err := readOptionalAlias(crumbs, fmt.Sprintf("%s alias（選填）：", providerName))
			if err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			if _, err := registry.Register(&r, candidate.Provider, candidate.Home, alias, false); err != nil {
				return err
			}
		}
	}
	saved := false
	if _, statErr := os.Stat(registryPath); os.IsNotExist(statErr) {
		err := registry.WithLock(registryPath, func() error {
			if _, statErr := os.Stat(registryPath); os.IsNotExist(statErr) {
				saved = true
				return registry.Save(registryPath, r)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if saved {
		offerSetupSharing(r)
	}
	return nil
}

// offerSetupSharing asks once, right after the first setup imported
// existing homes, whether the accounts of a provider should share the
// first one's settings. Imported homes usually have settings of their own,
// so sharing moves those aside, as 讓所有帳號共用設定 does.
func offerSetupSharing(r registry.Registry) {
	count := map[string]int{}
	for _, account := range r.Accounts {
		count[account.Provider]++
	}
	if count["claude"] < 2 && count["codex"] < 2 {
		return
	}
	choice, err := pickKey([]kv{
		{"own", "保留各自的設定"},
		{"share", "同 provider 的帳號都共用第一個帳號的設定（原本的設定會備份）"},
	}, breadcrumb(crumbSetup, crumbSetupShare), "匯入的帳號要共用設定嗎：", true)
	if err != nil || choice != "share" {
		return
	}
	shareAllAccountSettings(r)
}

func chooseRegisteredAccount(r registry.Registry, crumbs, prompt string) (string, error) {
	labels := accountLabels(r)
	candidates := make([]kv, 0, len(r.Accounts))
	for _, account := range registry.DisplayOrder(r) {
		candidates = append(candidates, kv{account.ID, labels[account.ID]})
	}
	return pickKey(candidates, crumbs, prompt, true)
}

// offerSharedSettings asks whether an account just added should read the
// same settings as the first account of its provider. Declining is a real
// choice, so this asks rather than decides. A brand-new home has nothing of
// its own yet; an existing home that was imported does, so replace moves
// each of its entries aside, named in the report, before linking. Each
// shared entry is reported on its own; one entry failing to link does not
// hide the others.
func offerSharedSettings(r registry.Registry, account registry.Account, crumbs string, replace bool) {
	source, found := registry.PrimaryAccount(r, account.Provider)
	if !found || source.ID == account.ID {
		return
	}
	labels := accountLabels(r)
	options := []kv{
		{"share", fmt.Sprintf("共用「%s」的設定", labels[source.ID])},
		{"own", "這個帳號自己一份設定"},
	}
	prompt := "新帳號的設定："
	if replace {
		// Keeping comes first: sharing replaces what the account has.
		options = []kv{
			{"own", "保留這個帳號自己的設定"},
			{"share", fmt.Sprintf("共用「%s」的設定（原本的設定會備份）", labels[source.ID])},
		}
		prompt = "匯入帳號的設定："
	}
	choice, err := pickKey(options, crumbs, prompt, true)
	if err != nil || choice != "share" {
		return
	}
	shares, err := registry.ShareSettings(source, account, replace)
	if err != nil {
		fmt.Printf("提醒：未能共用「%s」的設定：%s\n", labels[source.ID], err)
		return
	}
	var linked, already, failed int
	for _, share := range shares {
		if share.SourceMissing {
			continue
		}
		// Named before the error is handled: an entry moved aside by a
		// share that then failed is exactly the one nobody must lose.
		if share.Backup != "" {
			fmt.Printf("%s 原本的版本已備份到 %s\n", share.Name, displayPath(share.Backup))
		}
		if share.Err != nil {
			fmt.Printf("提醒：未能共用 %s：%s\n", share.Name, share.Err)
			failed++
			continue
		}
		if share.Linked {
			linked++
		} else {
			already++
		}
	}
	switch {
	case linked > 0 && failed == 0:
		fmt.Printf("設定已共用自「%s」。\n", labels[source.ID])
	case linked > 0 && failed > 0:
		fmt.Printf("設定已共用自「%s」的 %d/%d 個項目，其餘請見上方提醒。\n", labels[source.ID], linked+already, linked+already+failed)
	}
}

// shareAllAccountSettings relinks every account's shared entries onto the
// first account of its provider. Unlike account creation this replaces an
// entry the account already has, so the original is moved aside and named
// rather than assumed unwanted. Entries link independently: one refused or
// failed entry is reported without stopping the rest.
func shareAllAccountSettings(r registry.Registry) {
	labels := accountLabels(r)
	candidates := 0
	reported := false
	// examined is true once some entry actually had a source to compare
	// against, distinguishing "every entry already shared" from "the source
	// had nothing to share in the first place".
	examined := false
	for _, account := range registry.DisplayOrder(r) {
		source, found := registry.PrimaryAccount(r, account.Provider)
		if !found || source.ID == account.ID {
			continue
		}
		candidates++
		shares, err := registry.ShareSettings(source, account, true)
		if err != nil {
			fmt.Printf("%s：未共用：%s\n", labels[account.ID], err)
			reported = true
			continue
		}
		for _, share := range shares {
			if share.SourceMissing {
				continue
			}
			examined = true
			// Named before the error is handled: an entry moved aside by a
			// share that then failed is exactly the one nobody must lose.
			if share.Backup != "" {
				fmt.Printf("%s：%s 原本的版本已備份到 %s\n", labels[account.ID], share.Name, displayPath(share.Backup))
				reported = true
			}
			if share.Err != nil {
				fmt.Printf("%s：%s 未共用：%s\n", labels[account.ID], share.Name, share.Err)
				reported = true
				continue
			}
			if share.Linked {
				fmt.Printf("%s：%s 已改為共用「%s」的版本\n", labels[account.ID], share.Name, labels[source.ID])
				reported = true
			}
		}
	}
	switch {
	case candidates == 0:
		fmt.Println("沒有可以共用設定的對象。")
	case reported:
		return
	case examined:
		fmt.Println("所有帳號都已經在共用設定了。")
	default:
		fmt.Println("來源帳號沒有可共用的設定，未進行任何共用。")
	}
}

// manageAccounts is 帳號設定: four entries grouped by what they act on. Each
// entry returns errCancelled when backed out of, which lands back here.
func manageAccounts(registryPath string) error {
	crumbs := breadcrumb(crumbAccounts)
	actions := []kv{
		{"add", "新增帳號"},
		{"manage", "管理帳號"},
		{"sync", "跨帳號同步"},
		{"usage-dir", "用量資料目錄"},
	}
	for {
		action, err := pickKey(actions, crumbs, "選擇動作：", true)
		if err != nil {
			if errors.Is(err, errCancelled) {
				return nil
			}
			return err
		}
		actionCrumbs := breadcrumb(crumbAccounts, labelOf(actions, action))
		switch action {
		case "add":
			err = addAccount(registryPath, actionCrumbs)
		case "manage":
			err = manageRegisteredAccounts(registryPath, actionCrumbs)
		case "sync":
			err = syncAcrossAccounts(registryPath, actionCrumbs)
		case "usage-dir":
			err = setUsageDir(registryPath, actionCrumbs)
		}
		if err != nil && !errors.Is(err, errCancelled) {
			return err
		}
	}
}

// addAccount registers an account, either in a new home or in an existing
// one found on disk. A new home ends in its CLI, which logs it in; an
// existing home is usually already logged in, so it is only registered and
// offered the shared settings.
func addAccount(registryPath, crumbs string) error {
	var providers []kv
	for _, entry := range []struct{ id, cmd string }{{"claude", "claude"}, {"codex", "codex"}} {
		if _, err := exec.LookPath(entry.cmd); err == nil {
			providers = append(providers, kv{entry.id, registry.ProviderNames[entry.id]})
		}
	}
	if len(providers) == 0 {
		fmt.Println("提醒：沒有安裝 claude 或 codex CLI，無法新增帳號。")
		return nil
	}
	chosenProvider, err := pickKey(providers, crumbs, "選擇 provider：", true)
	if err != nil {
		return err
	}
	newHome, err := registry.SuggestAccountHome(registryPath, chosenProvider)
	if err != nil {
		return err
	}
	discovered, err := registry.Discover(registryPath)
	if err != nil {
		return err
	}
	var options []kv
	for _, d := range discovered {
		if d.Provider == chosenProvider {
			options = append(options, kv{"existing|" + d.Home, "使用既有目錄：" + displayPath(d.Home)})
		}
	}

	home := newHome
	existing := false
	if len(options) == 0 {
		confirmation, err := pickKey([]kv{
			{"confirm", fmt.Sprintf("建立帳號目錄：%s", displayPath(newHome))},
			{"cancel", "取消"},
		}, crumbs, "確認新增帳號：", true)
		if err != nil {
			return err
		}
		if confirmation != "confirm" {
			return nil
		}
	} else {
		options = append(options, kv{"new", "建立新目錄：" + displayPath(newHome)})
		selected, err := pickKey(options, crumbs, "選擇帳號目錄：", true)
		if err != nil {
			return err
		}
		if found, ok := strings.CutPrefix(selected, "existing|"); ok {
			home, existing = found, true
		}
	}

	alias, err := readOptionalAlias(crumbs, "")
	if err != nil {
		return err
	}
	account, err := registry.AddAccount(registryPath, chosenProvider, home, alias)
	if err != nil {
		warn(err)
		return nil
	}
	// The registry has to be reloaded: the account being offered a share
	// was only just added to it.
	updated, loadErr := registry.Load(registryPath)
	if existing {
		if loadErr == nil {
			fmt.Printf("已匯入「%s」：%s\n", accountLabels(updated)[account.ID], displayPath(account.Home))
			offerSharedSettings(updated, account, crumbs, true)
		}
		return nil
	}
	if loadErr == nil {
		offerSharedSettings(updated, account, crumbs, false)
	}
	// The interactive CLI, not the login subcommand: a brand new account
	// home has no onboarding state, so the CLI asks to log in on its first
	// run whatever the login subcommand already stored. Logging in there is
	// the same login, minus the second one.
	return provider.LaunchSession(account)
}

// manageRegisteredAccounts picks an account, then acts on it. Backing out of
// an account's actions, or removing it, returns to the account picker.
func manageRegisteredAccounts(registryPath, crumbs string) error {
	for {
		r, err := registry.Load(registryPath)
		if err != nil {
			return err
		}
		accountID, err := chooseRegisteredAccount(r, crumbs, "選擇帳號：")
		if err != nil {
			return err
		}
		if err := manageOneAccount(registryPath, accountID, crumbs); err != nil && !errors.Is(err, errCancelled) {
			return err
		}
	}
}

// manageOneAccount is the action list for one account. It stays open after
// an action so several can be done in a row, and returns nil once the
// account is removed, errCancelled when backed out of.
func manageOneAccount(registryPath, accountID, parentCrumbs string) error {
	for {
		r, err := registry.Load(registryPath)
		if err != nil {
			return err
		}
		account, err := registry.FindAccount(r, accountID)
		if err != nil {
			return err
		}
		label := accountLabels(r)[accountID]
		crumbs := parentCrumbs + " > " + label
		archiveLabel := "封存"
		if account.Archived {
			archiveLabel = "解除封存"
		}
		actions := []kv{
			{"login", "登入／重新登入"},
			{"rename", "修改 alias"},
			{"archive", archiveLabel},
			{"remove", "從 ach 移除"},
		}
		action, err := pickKey(actions, crumbs, "選擇動作：", true)
		if err != nil {
			return err
		}
		actionCrumbs := crumbs + " > " + labelOf(actions, action)
		switch action {
		case "login":
			return provider.Login(account)
		case "rename":
			alias, err := readOptionalAlias(actionCrumbs, "新的 alias（留空即清除）：")
			if err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			if err := registry.RenameAccount(registryPath, accountID, alias); err != nil {
				warn(err)
				continue
			}
			fmt.Printf("已更新「%s」的 alias。\n", label)
		case "archive":
			archived, err := registry.ToggleArchived(registryPath, accountID)
			if err != nil {
				warn(err)
				continue
			}
			if archived {
				fmt.Printf("已封存「%s」，資料與對話紀錄都沒動。\n", label)
				continue
			}
			if updated, err := registry.Load(registryPath); err == nil {
				label = accountLabels(updated)[accountID]
			}
			fmt.Printf("已解除封存「%s」。\n", label)
		case "remove":
			// 取消 comes first so a reflex Enter or 1 changes nothing.
			confirmation, err := pickKey([]kv{
				{"cancel", "取消"},
				{"confirm", fmt.Sprintf("只從 ach 移除「%s」，保留所有帳號資料", label)},
			}, actionCrumbs, "確認移除帳號：", true)
			if err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			if confirmation != "confirm" {
				continue
			}
			if err := registry.RemoveAccount(registryPath, accountID); err != nil {
				warn(err)
				continue
			}
			fmt.Printf("已移除「%s」，帳號資料保留在 %s。\n", label, displayPath(account.Home))
			return nil
		}
	}
}

// syncAcrossAccounts is 跨帳號同步: what one account has, carried to the
// others.
func syncAcrossAccounts(registryPath, crumbs string) error {
	actions := []kv{
		{"share", "讓所有帳號共用設定"},
		{"trust", "同步專案信任到其他帳號"},
	}
	for {
		action, err := pickKey(actions, crumbs, "選擇動作：", true)
		if err != nil {
			return err
		}
		actionCrumbs := crumbs + " > " + labelOf(actions, action)
		switch action {
		case "share":
			r, err := registry.Load(registryPath)
			if err != nil {
				return err
			}
			// 取消 comes first so a reflex Enter or 1 changes nothing.
			confirmation, err := pickKey([]kv{
				{"cancel", "取消"},
				{"confirm", "每個帳號都改讀第一個同 provider 帳號的設定檔"},
			}, actionCrumbs, "確認共用設定：", true)
			if err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			if confirmation == "confirm" {
				shareAllAccountSettings(r)
			}
		case "trust":
			if err := manageTrustSync(registryPath, actionCrumbs); err != nil && !errors.Is(err, errCancelled) {
				return err
			}
		}
	}
}

func setUsageDir(registryPath, crumbs string) error {
	input, err := readOptionalAlias(crumbs, "新的用量資料目錄（留空即清除，改用預設路徑）：")
	if err != nil {
		return err
	}
	resolved, err := registry.SetUsageDir(registryPath, input)
	if err != nil {
		warn(err)
		return nil
	}
	if resolved == "" {
		fmt.Println("用量資料目錄已清除，將使用預設路徑。")
	} else {
		fmt.Printf("用量資料目錄已設定為：%s\n", displayPath(resolved))
	}
	return nil
}

func manageTrustSync(registryPath, crumbs string) error {
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	labels := accountLabels(r)
	// Only Claude accounts keep project trust, so only they are offered,
	// and with fewer than two there is nothing to sync between.
	var candidates []kv
	for _, account := range registry.DisplayOrder(r) {
		if account.Provider == "claude" {
			candidates = append(candidates, kv{account.ID, labels[account.ID]})
		}
	}
	if len(candidates) < 2 {
		fmt.Println("沒有其他 Claude 帳號可以同步：專案信任只存在 Claude 帳號裡，至少要有兩個。")
		return nil
	}
	sourceID, err := pickKey(candidates, crumbs, "選擇來源 Claude 帳號：", true)
	if err != nil {
		return err
	}
	source, err := registry.FindAccount(r, sourceID)
	if err != nil {
		return err
	}

	fmt.Println("只補目標帳號缺的專案信任與權限欄位，不覆蓋既有值。")
	fmt.Println("目標帳號若有 Claude Code session 在跑，請先關閉，否則它結束時會把這次合併蓋回去。")
	confirmation, err := pickKey([]kv{
		{"confirm", fmt.Sprintf("將「%s」的專案信任同步到其他帳號", labels[source.ID])},
		{"cancel", "取消"},
	}, crumbs, "確認同步專案信任：", true)
	if err != nil {
		return err
	}
	if confirmation != "confirm" {
		return nil
	}

	results, err := registry.SyncProjectTrustToAll(r, source)
	if err != nil {
		return err
	}
	if len(results) == 0 {
		fmt.Println("沒有其他 Claude 帳號可以同步。")
		return nil
	}
	for _, result := range results {
		reportTrustSync(labels[result.Target.ID], result)
	}
	return nil
}

func reportTrustSync(label string, result registry.TrustSync) {
	if result.Err != nil {
		if result.Backup != "" {
			fmt.Printf("%s：同步失敗（%v），原設定已備份到 %s\n", label, result.Err, result.Backup)
		} else {
			fmt.Printf("%s：同步失敗（%v）\n", label, result.Err)
		}
		return
	}
	if result.Skipped != "" {
		fmt.Printf("%s：未同步（%s）\n", label, result.Skipped)
		return
	}
	fmt.Printf("%s：已補上 %d 個專案、%d 個欄位，原設定已備份到 %s\n", label, result.ProjectsAdded, result.FieldsFilled, result.Backup)
}

// launchAccount is the chat flow: account -> conversation, where the
// conversation list's first row starts a new one. ESC at the conversation
// list returns to the account picker; ESC at the account picker, or at the
// conversation list when a single account skipped the picker, is the flow's
// own cancellation, propagated to the caller. provider.LaunchSession and
// provider.ResumeSession exec, so this only returns when nothing could be
// launched or the user backed out.
func launchAccount(registryPath, usageDir string) error {
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	labels := accountLabels(r)
	var candidates []kv
	for _, account := range registry.DisplayOrder(r) {
		if cliInstalled(account) {
			candidates = append(candidates, kv{account.ID, labels[account.ID]})
		}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("no registered account has its provider CLI installed")
	}
	// With one account there is nothing to choose.
	single := len(candidates) == 1

	for {
		selected := candidates[0].Key
		if !single {
			selected, err = pickAccount(r, usageDir, candidates, breadcrumb(crumbChat), "選擇帳號：")
			if err != nil {
				return err
			}
		}
		account, err := registry.FindAccount(r, selected)
		if err != nil {
			return err
		}
		if err := pickAccountSession(account, labels[account.ID]); err != nil {
			if errors.Is(err, errCancelled) && !single {
				continue
			}
			return err
		}
		return nil
	}
}

// newChatKey is the conversation list row that starts a new conversation.
// Real rows are keyed by absolute session paths, which never look like it.
const newChatKey = ":new"

// pickAccountSession is the conversation step of the chat flow: a new
// conversation, a listed one, or one found by a typed id anywhere in the
// account. A typed id that matches nothing or cannot be looked up, or ESC in
// the "several matches" picker, reopens the list; ESC there returns
// errCancelled.
func pickAccountSession(account registry.Account, label string) error {
	project, err := os.Getwd()
	if err != nil {
		return err
	}
	crumbBase := breadcrumb(crumbChat, label)
	for {
		// A project with no conversations of its own is not a dead end: a
		// typed id still reaches every project.
		listing, listErr := sessionsForAccount(account, project)
		if listErr != nil {
			listing = session.CandidateList{}
		}
		rows := append([]session.Candidate{{Path: newChatKey, Description: "＋ 新開對話"}}, listing.Candidates...)
		path, typed, err := pickSession(rows, sessionListCrumb(crumbBase, listing, listErr), "選擇對話或輸入 ID：")
		if err != nil {
			return err
		}
		if path == newChatKey {
			return provider.LaunchSession(account)
		}
		if path != "" {
			sessionID, err := session.ID(path, account.Provider)
			if err != nil {
				return err
			}
			return provider.ResumeSession(account, sessionID, "")
		}

		matches, err := findSessionsByID(account, typed)
		if errors.Is(err, session.ErrIDTooShort) {
			warn(err)
			continue
		}
		if err != nil {
			return err
		}
		if len(matches) == 0 {
			warn(&noMatchError{id: typed})
			continue
		}
		if len(matches) == 1 {
			return provider.ResumeSession(account, matches[0].SessionID, matches[0].CWD)
		}
		resumeCandidates := make([]session.Candidate, len(matches))
		for i, match := range matches {
			resumeCandidates[i] = match.Candidate
		}
		path, err = pickSessionRow(resumeCandidates, crumbBase, "多筆符合，選擇要繼續的對話：")
		if err != nil {
			if errors.Is(err, errCancelled) {
				continue
			}
			return err
		}
		sessionID, err := session.ID(path, account.Provider)
		if err != nil {
			return err
		}
		chosen := matches[0]
		for _, match := range matches {
			if match.Path == path {
				chosen = match
			}
		}
		return provider.ResumeSession(account, sessionID, chosen.CWD)
	}
}

func findSessionsByID(account registry.Account, fragment string) ([]session.Match, error) {
	if account.Provider == "claude" {
		return session.FindClaudeByID(account.Home, fragment)
	}
	return session.FindCodexByID(account.Home, fragment)
}

// showUsage prints every registered account's Claude quota. It only reads
// snapshot files already in usageDir; it never queries an API or touches
// credentials. A usageDir that cannot be read is reported to the user rather
// than failing the view: every account still gets a row with no data, and the
// menu comes back either way.
func showUsage(registryPath, usageDir string) error {
	showCrumbs(breadcrumb(crumbUsage))
	r, err := registry.Load(registryPath)
	if err != nil {
		return err
	}
	snapshots, err := usage.LoadDir(usageDir)
	if err != nil {
		fmt.Printf("無法讀取用量資料目錄 %s：%v（以下顯示為沒有資料）\n", usageDir, err)
		snapshots = nil
	}
	matches := usage.MatchLatest(r.Accounts, snapshots)
	rows := usage.BuildRows(r, matches, time.Now())
	usage.Fprint(os.Stdout, rows, terminalWidth())
	fmt.Printf("資料來源目錄：%s\n", usageDir)
	if len(matches) == 0 {
		fmt.Println("目前沒有任何帳號的用量資料：這份資料由外部程式寫入該目錄（可用 ach usage record，見 README）。")
	}
	return nil
}

// ResolveUsageDir applies flag > stored setting > built-in default
// precedence for the usage view's snapshot directory. flagValue already
// carries the built-in default whenever flagExplicit is false, so falling
// back to it covers both "no stored setting" and "registry unreadable".
func ResolveUsageDir(registryPath, flagValue string, flagExplicit bool) string {
	if flagExplicit {
		return flagValue
	}
	if r, err := registry.LoadOrEmpty(registryPath); err == nil && r.UsageDir != "" {
		if dir, err := registry.ResolveHome(r.UsageDir); err == nil {
			return dir
		}
	}
	return flagValue
}

// Run drives the top-level menu loop until an account is launched (which
// execs and never returns) or the handoff flow returns. Backing out of a
// second-level picker lands back here rather than quitting, so a wrong turn
// costs one ESC instead of a restart.
//
// usageDirFlag and usageDirFlagExplicit are --usage-dir as parsed by the
// caller; the usage view re-resolves the directory on every visit so one set
// from 帳號設定 during this run takes effect without a restart.
func Run(registryPath, usageDirFlag string, usageDirFlagExplicit bool) error {
	if _, err := os.Stat(registryPath); os.IsNotExist(err) {
		if err := bootstrapRegistry(registryPath); err != nil {
			// A cancelled bootstrap wrote no registry, so the menu below
			// would fail on its first action; ending the run is the honest
			// outcome, and the next start re-enters bootstrap.
			if errors.Is(err, errCancelled) {
				fmt.Println("已取消初次設定。")
				return nil
			}
			return err
		}
	}
	for {
		action, err := pickKey([]kv{
			{"chat", crumbChat},
			{"handoff", crumbHandoff},
			{"accounts", crumbAccounts},
			{"usage", crumbUsage},
		}, breadcrumb(), "選擇功能：", true)
		if err != nil {
			if errors.Is(err, errCancelled) {
				return nil
			}
			return err
		}
		switch action {
		case "chat":
			usageDir := ResolveUsageDir(registryPath, usageDirFlag, usageDirFlagExplicit)
			if err := launchAccount(registryPath, usageDir); err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			return nil
		case "handoff":
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			usageDir := ResolveUsageDir(registryPath, usageDirFlag, usageDirFlagExplicit)
			if err := interactiveRegistryHandoff(registryPath, cwd, usageDir); err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
			return nil
		case "accounts":
			if err := manageAccounts(registryPath); err != nil {
				if errors.Is(err, errCancelled) {
					continue
				}
				return err
			}
		case "usage":
			usageDir := ResolveUsageDir(registryPath, usageDirFlag, usageDirFlagExplicit)
			if err := showUsage(registryPath, usageDir); err != nil {
				return err
			}
		}
	}
}
