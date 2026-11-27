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
	"flag"
	"log"

	"github.com/jdpedrie/psmith/server/providerauth/authtest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:19200", "address to listen on")
	flag.Parse()
	f, err := authtest.StartOn(*addr)
	if err != nil {
		log.Fatalf("fake-provider-auth: %v", err)
	}
	log.Printf("fake provider sign-in listening on %s", f.Server.URL)
	select {}
}
