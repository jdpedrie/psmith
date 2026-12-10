// fake-provider-auth serves stand-ins for OpenRouter's and ChatGPT's sign-in
// endpoints, for client test suites. Point psmithd at it with
// PSMITH_PROVIDER_AUTH_BASE=http://127.0.0.1:<port>.
//
//	go run ./cmd/fake-provider-auth -addr 127.0.0.1:19200
//
// GET /control reports its state and counters; POST /control changes who
// signs in and how the provider answers. See server/providerauth/authtest.
package main

import (
	"errors"
	"flag"
	"io"
	"log"
	"os"

	"github.com/jdpedrie/psmith/server/providerauth/authtest"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr, func(string) { select {} }))
}

// run serves the stand-in until serve returns; serve is handed the base URL.
func run(args []string, stderr io.Writer, serve func(url string)) int {
	f, err := start(args, stderr)
	if err != nil {
		return exitCode(err)
	}
	defer f.Server.Close()
	log.Printf("fake provider sign-in listening on %s", f.Server.URL)
	serve(f.Server.URL)
	return 0
}

// errUsage marks a flag error the FlagSet has already reported.
var errUsage = errors.New("usage")

// start parses the flags and brings the stand-in up. The caller closes
// f.Server.
func start(args []string, stderr io.Writer) (*authtest.Fake, error) {
	fs := flag.NewFlagSet("fake-provider-auth", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:19200", "address to listen on")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		return nil, errUsage
	}
	return authtest.StartOn(*addr)
}

// exitCode reports a start failure the way the flag package's ExitOnError
// and log.Fatalf do: 0 for -h, 2 for a bad flag, 1 with the error logged.
func exitCode(err error) int {
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	log.Printf("fake-provider-auth: %v", err)
	return 1
}
