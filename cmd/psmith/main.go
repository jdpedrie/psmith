// psmith is the operator-facing CLI for a running psmithd instance.
// Subcommands today: install (apply schema migrations), useradd (create
// a user account). Structured for trivial extension to passwd /
// userdel / etc as those needs arise.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches to a subcommand and returns the process exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		usage(stderr)
		return 2
	}

	switch args[0] {
	case "install":
		return installCmd(args[1:], stdout, stderr)
	case "useradd":
		return useraddCmd(ctx, args[1:], stdout, stderr)
	case "genkey":
		return genkeyCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "psmith: unknown subcommand %q\n\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `psmith — operator CLI for psmithd

Usage:
  psmith <subcommand> [flags]

Subcommands:
  install    Apply embedded schema migrations to the database.
  useradd    Create a user account.
  genkey     Mint a base64 master key for PSMITH_MASTER_KEY.

Run "psmith <subcommand> -h" for subcommand-specific help.
`)
}
