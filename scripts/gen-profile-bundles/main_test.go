package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
)

func TestRun_WritesADecodableBundle(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "nested", "profiles")
	var stdout, stderr bytes.Buffer
	if err := run([]string{"-out", dir}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}

	path := filepath.Join(dir, "crown-campaigns.psmithprofile")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte("PSMITHPROFILE\x00")) {
		t.Fatalf("bundle starts with %q, want the PSMITHPROFILE magic", raw[:14])
	}
	var b psmithv1.ProfileBundle
	if err := proto.Unmarshal(raw[len(bundleMagic):], &b); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if b.Version != 1 || b.ExportedBy != "psmith" {
		t.Errorf("version %d exported_by %q, want 1 and psmith", b.Version, b.ExportedBy)
	}
	if want := fmt.Sprintf("wrote %s (4 profiles, %d bytes)\n", path, len(raw)); stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_FlagAndFilesystemErrors(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"-nope"}, &stdout, &stderr); !errors.Is(err, errUsage) {
		t.Errorf("unknown flag: err = %v, want errUsage", err)
	}
	if !strings.Contains(stderr.String(), "flag provided but not defined: -nope") {
		t.Errorf("stderr = %q, want the flag package's complaint", stderr.String())
	}
	if err := run([]string{"-h"}, &stdout, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: err = %v, want flag.ErrHelp", err)
	}

	// A regular file where the output directory should be.
	file := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-out", file}, &stdout, &stderr); err == nil {
		t.Error("output path is a file: want an error")
	}

	// A directory squatting on the bundle's own filename makes the write fail
	// after MkdirAll succeeds.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "crown-campaigns.psmithprofile"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"-out", dir}, &stdout, &stderr)
	if err == nil || !strings.HasPrefix(err.Error(), "write "+dir) {
		t.Errorf("unwritable bundle: err = %v, want a write error naming the path", err)
	}
}

// The scenarios inherit the plugin and the framing from the base, so the
// parent links and the single plugin row are what make the bundle work.
func TestCrownCampaigns_Shape(t *testing.T) {
	t.Parallel()
	b := crownCampaigns()
	if len(b.Profiles) != 4 {
		t.Fatalf("%d profiles, want 4", len(b.Profiles))
	}
	base := b.Profiles[0]
	if base.Ref != "base" || base.ParentRef != "" || !base.ParentOnly {
		t.Errorf("base = ref %q parent %q parent_only %v", base.Ref, base.ParentRef, base.ParentOnly)
	}
	if len(base.Plugins) != 1 || base.Plugins[0].PluginName != "game_master" ||
		string(base.Plugins[0].Config) != `{"show_odds":true,"show_rolls":true}` {
		t.Errorf("base plugins = %v", base.Plugins)
	}
	if base.WelcomeMessage != nil {
		t.Error("the parent-only base should have no welcome message")
	}

	want := map[string]string{"crown": "The Crown", "regency": "The Regency", "usurper": "The Usurper"}
	for _, p := range b.Profiles[1:] {
		name, ok := want[p.Ref]
		if !ok {
			t.Errorf("unexpected scenario ref %q", p.Ref)
			continue
		}
		delete(want, p.Ref)
		if p.Name != name || p.ParentRef != "base" || p.ParentOnly {
			t.Errorf("%s: name %q parent %q parent_only %v", p.Ref, p.Name, p.ParentRef, p.ParentOnly)
		}
		if len(p.Plugins) != 0 {
			t.Errorf("%s carries %d plugin rows; scenarios inherit the base's", p.Ref, len(p.Plugins))
		}
		if p.SystemMessage == nil || !strings.HasPrefix(*p.SystemMessage, "Scenario: "+name+".") {
			t.Errorf("%s: system message does not open with its scenario name", p.Ref)
		}
		if p.WelcomeMessage == nil || !strings.HasSuffix(*p.WelcomeMessage, "and we begin.") {
			t.Errorf("%s: welcome message missing or off-pattern", p.Ref)
		}
		if p.Description == "" {
			t.Errorf("%s: empty description", p.Ref)
		}
	}
	if len(want) != 0 {
		t.Errorf("scenarios missing from the bundle: %v", want)
	}
}

func TestExitCode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err        error
		want       int
		wantStderr string
	}{
		{nil, 0, ""},
		{flag.ErrHelp, 0, ""},
		{errUsage, 2, ""},
		{errors.New("write x: disk full"), 1, "write x: disk full\n"},
	} {
		var stderr bytes.Buffer
		if got := exitCode(c.err, &stderr); got != c.want || stderr.String() != c.wantStderr {
			t.Errorf("exitCode(%v) = %d, stderr %q; want %d, %q", c.err, got, stderr.String(), c.want, c.wantStderr)
		}
	}
}
