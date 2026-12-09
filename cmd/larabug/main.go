// Command larabug checks that an application is set up for LaraBug, and sends
// a Go binary's modules to be checked for known vulnerabilities. It reads the
// same LB_ variables the SDK reads, so run it where the application runs:
//
//	larabug test              send a test report and say what LaraBug answered
//	larabug scan ./bin/server send the modules built into a binary now
//
// Install it with:
//
//	go install github.com/LaraBug/larabug-go/cmd/larabug@latest
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	larabug "github.com/LaraBug/larabug-go"
)

const usage = `Usage:
  larabug test             Send a test report and say whether LaraBug accepted it.
  larabug scan <binary>    Send the modules built into a Go binary to be checked.
  larabug version          Print the SDK's version.

It reads LB_DSN, APP_ENV and LB_ENVIRONMENTS as the SDK does.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return 2
	}

	switch args[0] {
	case "test":
		return test(out, errOut)
	case "scan":
		if len(args) != 2 {
			fmt.Fprint(errOut, usage)
			return 2
		}
		return scan(args[1], out, errOut)
	case "version":
		fmt.Fprintln(out, "larabug-go", larabug.Version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return 0
	}

	fmt.Fprintf(errOut, "Unknown command %q.\n\n%s", args[0], usage)
	return 2
}

// start starts the SDK without sending this command's own modules or
// telemetry.
func start(errOut io.Writer) (string, bool) {
	endpoint := ""
	err := larabug.Init(func(config *larabug.Config) {
		config.CVEScan = larabug.CVEScanOff
		config.Telemetry.Enabled = false
		if dsn, err := larabug.ParseDSN(config.DSN); err == nil {
			endpoint = dsn.Endpoint
		}
	})
	if err != nil {
		fmt.Fprintln(errOut, "LB_DSN is set, but it is not a valid DSN.")
		fmt.Fprintln(errOut, "It looks like https://login-key:project-key@www.larabug.com/api/log.")
		return "", false
	}
	return endpoint, true
}

func test(out, errOut io.Writer) int {
	endpoint, ok := start(errOut)
	if !ok {
		return 1
	}
	defer larabug.Close()

	if larabug.Enabled() {
		fmt.Fprintf(out, "Sending a test report to %s...\n", endpoint)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := larabug.SendTestReport(ctx)

	if result.OK() {
		fmt.Fprintln(out, result)
		return 0
	}
	fmt.Fprintln(errOut, result)
	return 1
}

func scan(binary string, out, errOut io.Writer) int {
	if enabled, set := os.LookupEnv("LB_CVE_ENABLED"); set {
		switch enabled {
		case "false", "0", "off", "no", "FALSE", "False":
			fmt.Fprintln(errOut, "Sending the modules is turned off with LB_CVE_ENABLED=false.")
			return 1
		}
	}

	if _, ok := start(errOut); !ok {
		return 1
	}
	defer larabug.Close()

	if !larabug.Enabled() {
		fmt.Fprintln(errOut, "LaraBug is not running here. Run larabug test to see why.")
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := larabug.ScanBinary(ctx, binary)
	if err != nil {
		fmt.Fprintf(errOut, "%s is not a Go binary with module information: %v\n", binary, err)
		return 1
	}

	fmt.Fprintf(out, "Sent %d modules to LaraBug.\n", result.Modules)
	if result.OK() {
		fmt.Fprintln(out, result)
		return 0
	}
	fmt.Fprintln(errOut, result)
	return 1
}
