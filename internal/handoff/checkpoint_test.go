package handoff

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTest(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const oldLine = `{"type":"user","message":{"content":"old task"}}` + "\n"
const tailLine = `{"type":"user","message":{"content":"new decision"}}` + "\n"
const toolLine = `{"type":"user","message":{"content":[{"type":"tool_result","content":"test passed"}]}}` + "\n"

func makeCheckpoint(t *testing.T) (dir, source, cpDir, anchorFile, summaryFile string) {
	t.Helper()
	dir = t.TempDir()
	source = filepath.Join(dir, "s1.jsonl")
	cpDir = filepath.Join(dir, "checkpoints")
	anchorFile = filepath.Join(dir, "anchor.json")
	summaryFile = filepath.Join(dir, "summary.md")
	writeTest(t, source, oldLine)
	a, err := CaptureAnchor(source, "claude", "s1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(a)
	writeTest(t, anchorFile, string(raw))
	writeTest(t, summaryFile, "# Continue\nold decision recorded\n")
	return
}

func TestCheckpointWithAppendedTailAndFullSnapshot(t *testing.T) {
	dir, source, cp, anchor, summary := makeCheckpoint(t)
	writeTest(t, source, oldLine+tailLine+toolLine)
	if err := SaveCheckpoint(cp, anchor, summary); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "project")
	artifact, err := CreateWithCheckpoint(source, target, "claude", cp)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTest(t, filepath.Join(artifact, "checkpoint.md")); got != readTest(t, summary) {
		t.Fatal("wrong summary")
	}
	delta := readTest(t, filepath.Join(artifact, "delta.md"))
	if !strings.Contains(delta, "new decision") || !strings.Contains(delta, "source line 2") || strings.Contains(delta, "old task") {
		t.Fatalf("bad delta: %q", delta)
	}
	if readTest(t, filepath.Join(artifact, "delta.jsonl")) != tailLine+toolLine {
		t.Fatal("raw delta changed")
	}
	if readTest(t, filepath.Join(artifact, "source.jsonl")) != oldLine+tailLine+toolLine || readTest(t, source) != oldLine+tailLine+toolLine {
		t.Fatal("source altered")
	}
	prompt := ContinuationPrompt(artifact)
	if !strings.Contains(prompt, "checkpoint.md") || !strings.Contains(prompt, "delta.md") || !strings.Contains(prompt, "delta.jsonl") {
		t.Fatal(prompt)
	}
	for _, name := range []string{"checkpoint.md", "delta.md", "delta.jsonl"} {
		info, err := os.Stat(filepath.Join(artifact, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("unsafe file permission", name, err)
		}
	}
	if !strings.Contains(readTest(t, filepath.Join(artifact, "manifest.json")), "prefix_sha256") {
		t.Fatal("missing checkpoint manifest")
	}
}

func TestCheckpointFallback(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		provider  string
	}{
		{"rewritten", strings.Replace(oldLine, "old task", "edited task", 1) + tailLine, "claude"},
		{"truncated", "", "claude"},
		{"invalid tail", oldLine + "{partial", "claude"},
		{"oversized tail", oldLine + strings.Repeat(tailLine, 100000), "claude"},
		{"wrong provider", oldLine + tailLine, "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, source, cp, anchor, summary := makeCheckpoint(t)
			if err := SaveCheckpoint(cp, anchor, summary); err != nil {
				t.Fatal(err)
			}
			writeTest(t, source, tc.raw)
			a, err := CreateWithCheckpoint(source, filepath.Join(dir, "project"), tc.provider, cp)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(a, "checkpoint.md")); !os.IsNotExist(err) {
				t.Fatal("invalid checkpoint was used")
			}
			if !strings.Contains(ContinuationPrompt(a), "transcript.md") {
				t.Fatal("missing full fallback")
			}
			if readTest(t, filepath.Join(a, "source.jsonl")) != tc.raw {
				t.Fatal("full snapshot changed")
			}
		})
	}
}

func TestFailedSaveDoesNotReplaceExistingCheckpoint(t *testing.T) {
	dir, source, cp, anchor, summary := makeCheckpoint(t)
	if err := SaveCheckpoint(cp, anchor, summary); err != nil {
		t.Fatal(err)
	}
	writeTest(t, source, "different\n")
	writeTest(t, summary, "new summary")
	if err := SaveCheckpoint(cp, anchor, summary); err == nil {
		t.Fatal("rewritten source accepted")
	}
	writeTest(t, source, oldLine+tailLine)
	a, err := CreateWithCheckpoint(source, filepath.Join(dir, "project"), "claude", cp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readTest(t, filepath.Join(a, "checkpoint.md")), "new summary") {
		t.Fatal("failed save replaced old checkpoint")
	}
}

func TestDifferentSourceNeverUsesCheckpoint(t *testing.T) {
	dir, _, cp, anchor, summary := makeCheckpoint(t)
	if err := SaveCheckpoint(cp, anchor, summary); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "s2.jsonl")
	writeTest(t, other, oldLine+tailLine)
	a, err := CreateWithCheckpoint(other, filepath.Join(dir, "project"), "claude", cp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a, "checkpoint.md")); !os.IsNotExist(err) {
		t.Fatal("checkpoint used for another source")
	}
}

func TestAnchorOnlyCompleteSourcePrefix(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "s1.jsonl")
	writeTest(t, source, oldLine+strings.TrimSuffix(tailLine, "\n"))
	a, err := CaptureAnchor(source, "claude", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if a.PrefixBytes != len(oldLine) {
		t.Fatal("incomplete final record anchored")
	}
	if _, err := CaptureAnchor(source, "claude", "s2"); err == nil {
		t.Fatal("mismatched id accepted")
	}
}
