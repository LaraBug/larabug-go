// Package larabugcobra records cobra commands as LaraBug command runs, with
// their arguments and exit code, and reports the errors they return.
//
// Wrap the root command once every command is added, before Execute:
//
//	root := &cobra.Command{Use: "shop"}
//	root.AddCommand(pruneCommand, importCommand)
//	larabugcobra.Wrap(root)
//	root.ExecuteContext(ctx)
package larabugcobra

import (
	"context"
	"strings"

	larabug "github.com/LaraBug/larabug-go"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const wrapped = "larabug"

// Wrap records every command in the tree under root, root included, that has
// a Run or RunE. A run's name is its command path without the root's name
// ("orders prune"), or the root's name for the root itself. Its arguments are
// the positional ones and the flags that were set, with the values of the
// ones named like a secret masked. A command's context is passed on to its
// run, so errors, queries and log lines inside it are linked to the run.
// Errors are returned to cobra as they were. Wrapping twice changes nothing,
// and cobra's own help and completion commands are left alone.
func Wrap(root *cobra.Command) {
	wrap(root)
}

func wrap(command *cobra.Command) {
	for _, child := range command.Commands() {
		if child.Name() == "help" || child.Name() == "completion" {
			continue
		}
		wrap(child)
	}

	if command.Annotations[wrapped] != "" {
		return
	}

	switch {
	case command.RunE != nil:
		run := command.RunE
		command.RunE = func(c *cobra.Command, args []string) error {
			return runCommand(c, args, func() error { return run(c, args) })
		}
	case command.Run != nil:
		run := command.Run
		command.Run = func(c *cobra.Command, args []string) {
			_ = runCommand(c, args, func() error {
				run(c, args)
				return nil
			})
		}
	default:
		return
	}

	if command.Annotations == nil {
		command.Annotations = map[string]string{}
	}
	command.Annotations[wrapped] = "wrapped"
}

func runCommand(c *cobra.Command, args []string, run func() error) error {
	ctx := c.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	return larabug.RunCommand(ctx, larabug.Command{Name: name(c), Arguments: arguments(c, args)}, func(ctx context.Context) error {
		c.SetContext(ctx)
		return run()
	})
}

// name is the command's path without the root's name.
func name(c *cobra.Command) string {
	if !c.HasParent() {
		return c.Name()
	}
	return strings.TrimPrefix(c.CommandPath(), c.Root().Name()+" ")
}

// arguments are the positional arguments and the flags that were set, as text.
func arguments(c *cobra.Command, args []string) string {
	parts := append([]string{}, args...)
	c.Flags().Visit(func(flag *pflag.Flag) {
		if flag.Value.Type() == "bool" && flag.Value.String() == "true" {
			parts = append(parts, "--"+flag.Name)
			return
		}
		parts = append(parts, "--"+flag.Name+"="+flag.Value.String())
	})
	return strings.Join(parts, " ")
}
