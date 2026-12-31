package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/tsai41/agent-conversation-handoff/internal/handoff"
)

func checkpointCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: ach checkpoint anchor|save")
	}
	switch args[0] {
	case "anchor":
		f := flag.NewFlagSet("checkpoint anchor", flag.ContinueOnError)
		source := f.String("session", "", "source conversation JSONL")
		provider := f.String("source-type", "claude", "provider")
		session := f.String("session-id", "", "source session id")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *source == "" || f.NArg() != 0 {
			return fmt.Errorf("--session is required")
		}
		a, err := handoff.CaptureAnchor(*source, *provider, *session)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(a)
	case "save":
		f := flag.NewFlagSet("checkpoint save", flag.ContinueOnError)
		anchor := f.String("anchor", "", "anchor JSON from checkpoint anchor")
		summary := f.String("summary", "", "source-agent Markdown summary")
		registry := f.String("registry", defaultRegistryPath(), "account registry path")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *anchor == "" || *summary == "" || *registry == "" || f.NArg() != 0 {
			return fmt.Errorf("--anchor and --summary are required")
		}
		return handoff.SaveCheckpoint(handoff.CheckpointDir(*registry), *anchor, *summary)
	default:
		return fmt.Errorf("unknown checkpoint subcommand")
	}
}
