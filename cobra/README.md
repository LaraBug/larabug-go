# LaraBug for cobra

Records [cobra](https://github.com/spf13/cobra) commands as LaraBug command runs, with their arguments and exit code, and reports the errors they return. See the [main README](../README.md) for setting up the SDK.

```
go get github.com/LaraBug/larabug-go/cobra
```

Wrap the root command once every command is added, before it runs:

```go
root := &cobra.Command{Use: "shop"}
root.AddCommand(ordersCommand)
larabugcobra.Wrap(root)

if err := root.ExecuteContext(ctx); err != nil {
	os.Exit(1)
}
```

Every command with a `Run` or `RunE` is recorded, the root included. A run is named by its command path without the root's name (`orders prune`), or by the root's name for the root itself. Its arguments are the positional ones and the flags that were set (`eu --days=7 --verbose`), with the value of a flag named like a secret masked (`--api-token=***`). The exit code is 0 when the command returns nil, otherwise the error's `ExitCode()` when it has one, or 1. The error is reported and returned to cobra as it was.

The command's context is passed on, so errors, queries and log lines inside it, made with `cmd.Context()`, are linked to the run. Cobra's own `help` and `completion` commands are not recorded. Commands added after `Wrap` are not wrapped.
