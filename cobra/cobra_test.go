package larabugcobra

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/LaraBug/larabug-go/internal/larabugtest"
	"github.com/spf13/cobra"
)

type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e exitError) ExitCode() int { return e.code }

// shop is a command tree: a root that runs, a group without a run, and
// commands under it.
func shop(failWith error, inside *string) *cobra.Command {
	root := &cobra.Command{Use: "shop", Run: func(*cobra.Command, []string) {}, SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("verbose", false, "")

	orders := &cobra.Command{Use: "orders"}
	prune := &cobra.Command{Use: "prune", RunE: func(c *cobra.Command, _ []string) error {
		*inside = larabug.TraceID(c.Context())
		return failWith
	}}
	prune.Flags().Int("days", 30, "")
	prune.Flags().String("api-token", "", "")
	orders.AddCommand(prune)
	root.AddCommand(orders)

	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	return root
}

func TestRecordsACommandWithItsNameAndArguments(t *testing.T) {
	lb := larabugtest.Start(t)
	var inside string
	root := shop(nil, &inside)
	Wrap(root)
	Wrap(root) // twice changes nothing

	root.SetArgs([]string{"orders", "prune", "eu", "--days=7", "--api-token=abc123", "--verbose"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	root.SetArgs(nil)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	lb.Flush(t)

	commands := lb.Commands()
	if len(commands) != 2 {
		t.Fatalf("expected two runs, got %d", len(commands))
	}
	prune := commands[0]
	if prune["command"] != "orders prune" || prune["exit_code"] != float64(0) || prune["trace_id"] != inside {
		t.Errorf("command: %v", prune)
	}
	if prune["arguments"] != "eu --api-token=*** --days=7 --verbose" {
		t.Errorf("arguments: %v", prune["arguments"])
	}
	if commands[1]["command"] != "shop" || commands[1]["arguments"] != "" {
		t.Errorf("root: %v", commands[1])
	}
}

func TestPassesErrorsOnAndRecordsTheExitCode(t *testing.T) {
	lb := larabugtest.Start(t)
	var inside string

	failing := errors.New("the orders table is locked")
	root := shop(failing, &inside)
	Wrap(root)
	root.SetArgs([]string{"orders", "prune"})
	if err := root.Execute(); err != failing {
		t.Errorf("the error was not passed on: %v", err)
	}

	root = shop(exitError{code: 3}, &inside)
	Wrap(root)
	root.SetArgs([]string{"orders", "prune"})
	_ = root.Execute()
	lb.Flush(t)

	commands := lb.Commands()
	if len(commands) != 2 || commands[0]["exit_code"] != float64(1) || commands[1]["exit_code"] != float64(3) {
		t.Fatalf("commands: %v", commands)
	}
	reports := lb.Reports()
	if len(reports) != 2 || reports[0]["exception"] != "the orders table is locked" || reports[0]["trace_id"] != commands[0]["trace_id"] {
		t.Errorf("reports: %v", reports)
	}
	if name := reports[0]["custom_data"].(map[string]any)["command"].(map[string]any)["name"]; name != "orders prune" {
		t.Errorf("the report names the command: %v", name)
	}
}

func TestLeavesHelpAndCompletionAlone(t *testing.T) {
	lb := larabugtest.Start(t)
	var inside string
	root := shop(nil, &inside)
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	Wrap(root)

	for _, args := range [][]string{{"help"}, {"completion", "bash"}, {"orders", "--help"}} {
		root.SetArgs(args)
		_ = root.Execute()
	}
	lb.Flush(t)

	if commands := lb.Commands(); len(commands) != 0 {
		t.Errorf("recorded: %v", commands)
	}
}
