package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/preferences"
)

func replyPreferences(dir, database string) func() string {
	if dir == "" {
		return nil
	}
	store, err := preferences.Open(dir, database)
	if err == nil {
		_, err = store.ReadForReply()
	}
	if err != nil {
		slog.Warn("Work reply preferences unavailable", "error", err)
		return nil
	}
	return func() string { p, _ := store.ReadForReply(); return p.Text }
}

func managePreferences(args []string, input io.Reader, output io.Writer) error {
	const usage = "usage: pmc-server preferences show|set|clear|check --dir DIR --db FILE [--expect REV]; set reads Markdown from stdin"
	if len(args) == 0 {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("preferences", flag.ContinueOnError)
	dir := flags.String("dir", "", "absolute host-managed directory")
	db := flags.String("db", defaultDatabase(), "workspace database path")
	expect := flags.String("expect", "", "revision from show; new for first publication")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}
	store, err := preferences.Open(*dir, *db)
	if err != nil {
		return err
	}
	var p preferences.Snapshot
	switch args[0] {
	case "show":
		p, err = store.Read()
	case "check":
		p, err = store.ReadForReply()
	case "set", "clear":
		if *expect == "" {
			return errors.New("--expect is required; show the current preferences first")
		}
		var body []byte
		if args[0] == "set" {
			body, err = io.ReadAll(io.LimitReader(input, preferences.MaxBytes+1))
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(body)) == "" {
				return errors.New("provide expression preferences on stdin, or use clear")
			}
		}
		p, err = store.Save(*expect, string(body))
	default:
		return errors.New(usage)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(p)
}
