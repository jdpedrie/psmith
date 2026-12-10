package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestStart_ServesTheStandInOnTheGivenAddress(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	f, err := start([]string{"-addr", "127.0.0.1:0"}, &stderr)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer f.Server.Close()
	if !strings.HasPrefix(f.Server.URL, "http://127.0.0.1:") {
		t.Fatalf("URL = %q, want a loopback address", f.Server.URL)
	}

	resp, err := http.Post(f.Server.URL+"/control", "application/json", strings.NewReader(`{"sub":"user-9","deny_authorize":true}`))
	if err != nil {
		t.Fatalf("POST /control: %v", err)
	}
	resp.Body.Close()

	resp, err = http.Get(f.Server.URL + "/control")
	if err != nil {
		t.Fatalf("GET /control: %v", err)
	}
	defer resp.Body.Close()
	var state struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		DenyAuthorize bool   `json:"deny_authorize"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if state.Sub != "user-9" || !state.DenyAuthorize || state.Email != "pat@example.com" {
		t.Errorf("state = %+v, want the posted sub and deny flag over the default email", state)
	}
}

func TestStart_Errors(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if _, err := start([]string{"-bogus"}, &stderr); !errors.Is(err, errUsage) {
		t.Errorf("unknown flag: err = %v, want errUsage", err)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined: -bogus") {
		t.Errorf("stderr = %q, want the flag complaint", stderr.String())
	}
	if _, err := start([]string{"-h"}, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}
	if !strings.Contains(stderr.String(), "address to listen on") {
		t.Errorf("-h should print the flag's help, got %q", stderr.String())
	}

	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if f, err := start([]string{"-addr", held.Addr().String()}, &stderr); err == nil {
		f.Server.Close()
		t.Error("address already in use: want an error")
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	return &logged
}

func TestRun_ServesUntilTheCallbackReturns(t *testing.T) {
	logged := captureLog(t)
	var url string
	var status int
	code := run([]string{"-addr", "127.0.0.1:0"}, io.Discard, func(u string) {
		url = u
		resp, err := http.Get(u + "/control")
		if err != nil {
			t.Errorf("GET /control while serving: %v", err)
			return
		}
		resp.Body.Close()
		status = resp.StatusCode
	})
	if code != 0 || status != http.StatusOK {
		t.Fatalf("exit %d, /control status %d; want 0 and 200", code, status)
	}
	if want := "fake provider sign-in listening on " + url + "\n"; logged.String() != want {
		t.Errorf("logged %q, want %q", logged.String(), want)
	}
	if _, err := http.Get(url + "/control"); err == nil {
		t.Error("the stand-in should stop listening once run returns")
	}

	called := false
	if code := run([]string{"-bogus"}, io.Discard, func(string) { called = true }); code != 2 || called {
		t.Errorf("bad flag: exit %d, served %v; want 2 and never served", code, called)
	}
}

func TestExitCode(t *testing.T) {
	logged := captureLog(t)
	if got := exitCode(flag.ErrHelp); got != 0 {
		t.Errorf("-h exits %d, want 0", got)
	}
	if got := exitCode(errUsage); got != 2 {
		t.Errorf("bad flag exits %d, want 2", got)
	}
	if logged.Len() != 0 {
		t.Errorf("flag errors are already reported; logged %q", logged.String())
	}
	if got := exitCode(errors.New("listen tcp: address in use")); got != 1 {
		t.Errorf("start failure exits %d, want 1", got)
	}
	if logged.String() != "fake-provider-auth: listen tcp: address in use\n" {
		t.Errorf("logged %q", logged.String())
	}
}
