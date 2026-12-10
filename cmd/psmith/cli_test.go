package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/jdpedrie/psmith/server/testutil"
)

// freshDSN is freshDB as a URL and a handle: an empty database with the
// extensions installed, reached as the superuser so installCmd can run its
// preflight.
func freshDSN(t *testing.T) (string, *sql.DB) {
	t.Helper()
	db := freshDB(t)
	var name string
	if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatalf("test db name: %v", err)
	}
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable",
		envOr("PGTESTDB_USER", "clark"), envOr("PGTESTDB_PASSWORD", "clark"),
		envOr("PGTESTDB_HOST", "localhost"), envOr("PGTESTDB_PORT", "5433"), name)
	// What install creates belongs to the superuser, so assertions read
	// through the same role.
	master, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open master conn: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	return dsn, master
}

// clearDSNEnv keeps the developer's own PSMITH_DSN / DATABASE_URL out of a
// test that is checking which one a command picks.
func clearDSNEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PSMITH_DSN", "")
	t.Setenv("DATABASE_URL", "")
}

func TestRun_Dispatch(t *testing.T) {
	const usageHead = "psmith — operator CLI for psmithd\n"
	for _, c := range []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"no subcommand", nil, 2, "", usageHead},
		{"help", []string{"help"}, 0, usageHead, ""},
		{"-h", []string{"-h"}, 0, usageHead, ""},
		{"--help", []string{"--help"}, 0, usageHead, ""},
		{"unknown", []string{"frobnicate"}, 2, "", "psmith: unknown subcommand \"frobnicate\"\n\n" + usageHead},
		{"useradd reached", []string{"useradd"}, 2, "", "psmith useradd: -u <username> is required\n"},
		{"install reached", []string{"install", "-nope"}, 2, "", "flag provided but not defined: -nope\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(t.Context(), c.args, &stdout, &stderr); got != c.wantCode {
				t.Errorf("exit %d, want %d", got, c.wantCode)
			}
			if !strings.HasPrefix(stdout.String(), c.wantStdout) || (c.wantStdout == "" && stdout.Len() != 0) {
				t.Errorf("stdout = %q, want prefix %q", stdout.String(), c.wantStdout)
			}
			if !strings.HasPrefix(stderr.String(), c.wantStderr) || (c.wantStderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), c.wantStderr)
			}
		})
	}

	// Every subcommand the dispatcher knows is in the usage text.
	var stdout, stderr bytes.Buffer
	run(t.Context(), []string{"help"}, &stdout, &stderr)
	for _, sub := range []string{"install", "useradd", "genkey"} {
		if !strings.Contains(stdout.String(), "\n  "+sub+" ") {
			t.Errorf("usage does not list %q", sub)
		}
	}
}

func TestGenkey(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"genkey"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	out := stdout.String()
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout = %q, want exactly the key and a newline", out)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(out, "\n"))
	if err != nil || len(key) != 32 {
		t.Fatalf("key decodes to %d bytes (err %v), want 32", len(key), err)
	}

	var second bytes.Buffer
	genkeyCmd(nil, &second, &stderr)
	if second.String() == out {
		t.Error("two runs minted the same key")
	}

	stdout.Reset()
	if code := genkeyCmd([]string{"-h"}, &stdout, &stderr); code != 2 {
		t.Errorf("-h exits %d, want 2", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "Usage: psmith genkey") {
		t.Errorf("-h: stdout %q stderr %q, want only usage on stderr", stdout.String(), stderr.String())
	}
}

func TestInstallCmd_FreshThenNoop(t *testing.T) {
	dsn, db := freshDSN(t)
	clearDSNEnv(t)

	var stdout, stderr bytes.Buffer
	if code := installCmd([]string{"-db", dsn}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	m := regexp.MustCompile(`^applied (\d+) migration\(s\); now at version (\d+)\n$`).FindStringSubmatch(stdout.String())
	if m == nil {
		t.Fatalf("stdout = %q, want the applied summary", stdout.String())
	}
	// From an empty database the count applied is the version reached.
	if m[1] != m[2] {
		t.Errorf("applied %s but now at version %s", m[1], m[2])
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		t.Fatalf("users table missing after install: %v", err)
	}

	stdout.Reset()
	if code := installCmd([]string{"-db", dsn}, &stdout, &stderr); code != 0 {
		t.Fatalf("second install: exit %d, stderr %q", code, stderr.String())
	}
	if want := "already at migration " + m[2] + ", no changes\n"; stdout.String() != want {
		t.Errorf("second install stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestInstallCmd_TargetAndStatus(t *testing.T) {
	dsn, db := freshDSN(t)
	clearDSNEnv(t)
	// The DSN comes from the environment here; PSMITH_DSN outranks
	// DATABASE_URL, which points nowhere.
	t.Setenv("PSMITH_DSN", dsn)
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:1/none?sslmode=disable")

	var stdout, stderr bytes.Buffer
	if code := installCmd([]string{"-target", "1"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if stdout.String() != "applied 1 migration(s); now at version 1\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'profile_plugins')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("-target 1 applied later migrations")
	}

	stdout.Reset()
	if code := installCmd([]string{"-status"}, &stdout, &stderr); code != 0 {
		t.Fatalf("-status: exit %d, stderr %q", code, stderr.String())
	}
	status := stdout.String()
	var applied, pending string
	for _, line := range strings.Split(status, "\n") {
		if strings.Contains(line, "00001_initial.sql") {
			applied = line
		}
		if strings.Contains(line, "00004_profile_plugins.sql") {
			pending = line
		}
	}
	if applied == "" || strings.Contains(applied, "Pending") {
		t.Errorf("status should show 00001 applied, got line %q in:\n%s", applied, status)
	}
	if !strings.Contains(pending, "Pending") {
		t.Errorf("status should show 00004 pending, got line %q", pending)
	}
	var v int64
	if err := db.QueryRow(`SELECT max(version_id) FROM goose_db_version`).Scan(&v); err != nil || v != 1 {
		t.Errorf("-status moved the database to version %d (err %v)", v, err)
	}
}

func TestInstallCmd_Failures(t *testing.T) {
	clearDSNEnv(t)

	t.Run("bad flag", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := installCmd([]string{"-target", "soon"}, &stdout, &stderr); code != 2 {
			t.Errorf("exit %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "Usage: psmith install [flags]") {
			t.Errorf("stderr = %q, want usage", stderr.String())
		}
	})

	t.Run("malformed dsn", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := installCmd([]string{"-db", "postgres://u:p@host:notaport/db"}, &stdout, &stderr); code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
		// database/sql defers parsing to the first connection, so this
		// surfaces at the ping.
		if !strings.HasPrefix(stderr.String(), "psmith install: connect: cannot parse ") {
			t.Errorf("stderr = %q", stderr.String())
		}
	})

	t.Run("unreachable database, password redacted", func(t *testing.T) {
		// DATABASE_URL is the last resort before the built-in default.
		t.Setenv("DATABASE_URL", "postgres://ops:hunter2@127.0.0.1:1/none?sslmode=disable")
		var stdout, stderr bytes.Buffer
		if code := installCmd(nil, &stdout, &stderr); code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
		got := stderr.String()
		if !strings.HasPrefix(got, "psmith install: connect: ") {
			t.Errorf("stderr = %q", got)
		}
		if !strings.Contains(got, "  (target: postgres://ops:***@127.0.0.1:1/none?sslmode=disable)\n") {
			t.Errorf("stderr = %q, want the redacted target", got)
		}
		if strings.Contains(got, "hunter2") {
			t.Error("the password leaked into the error output")
		}
		if stdout.Len() != 0 {
			t.Errorf("stdout = %q", stdout.String())
		}
	})

	t.Run("missing extension", func(t *testing.T) {
		dsn, db := freshDSN(t)
		saved := requiredExtensions
		requiredExtensions = []string{"psmith_no_such_extension"}
		t.Cleanup(func() { requiredExtensions = saved })

		var stdout, stderr bytes.Buffer
		if code := installCmd([]string{"-db", dsn}, &stdout, &stderr); code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
		if !strings.HasPrefix(stderr.String(), `psmith install: ensure extensions: extension "psmith_no_such_extension": `) ||
			!strings.Contains(stderr.String(), "install it once as a superuser") {
			t.Errorf("stderr = %q", stderr.String())
		}
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'users')`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Error("migrations ran although the extension preflight failed")
		}
	})
}

// A database that already holds something install did not put there. Each
// case pre-creates the object that makes one goose step fail.
func TestInstallCmd_SurfacesGooseErrors(t *testing.T) {
	clearDSNEnv(t)
	const squatter = `CREATE TABLE users (id int)`
	const badVersionTable = `CREATE TABLE goose_db_version (unrelated int)`
	for _, c := range []struct {
		name, setup string
		args        []string
		wantStderr  string
	}{
		{"up", squatter, nil, "psmith install: "},
		{"up to target", squatter, []string{"-target", "1"}, "psmith install: "},
		{"current version", badVersionTable, nil, "psmith install: read current version: "},
		{"status", badVersionTable, []string{"-status"}, "psmith install: status: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			dsn, db := freshDSN(t)
			if _, err := db.Exec(c.setup); err != nil {
				t.Fatalf("setup: %v", err)
			}
			var stdout, stderr bytes.Buffer
			if code := installCmd(append([]string{"-db", dsn}, c.args...), &stdout, &stderr); code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if !strings.HasPrefix(stderr.String(), c.wantStderr) || !strings.HasSuffix(stderr.String(), "\n") {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), c.wantStderr)
			}
			if strings.Contains(stdout.String(), "applied") || strings.Contains(stdout.String(), "no changes") {
				t.Errorf("stdout = %q claims success", stdout.String())
			}
		})
	}
}

func TestStdLoggerPrintfWritesToItsWriter(t *testing.T) {
	var out bytes.Buffer
	stdLogger{stdout: &out}.Printf("%s at %d\n", "v", 3)
	if out.String() != "v at 3\n" {
		t.Errorf("got %q", out.String())
	}
}

func stubPassword(t *testing.T, pw string, err error) *int {
	t.Helper()
	calls := 0
	saved := readPassword
	readPassword = func() (string, error) { calls++; return pw, err }
	t.Cleanup(func() { readPassword = saved })
	return &calls
}

func TestUseraddCmd_CreatesUsers(t *testing.T) {
	pool := testutil.Pool(t)
	dsn := pool.Config().ConnString()
	clearDSNEnv(t)
	prompts := stubPassword(t, "from-prompt", nil)

	lookup := func(name string) (hash string, admin bool) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `SELECT password_hash, is_admin FROM users WHERE username = $1`, name).Scan(&hash, &admin); err != nil {
			t.Fatalf("look up %q: %v", name, err)
		}
		return
	}

	var stdout, stderr bytes.Buffer
	if code := useraddCmd(t.Context(), []string{"-u", "ada", "-p", "s3cret", "-db", dsn}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if stdout.String() != "created admin \"ada\"\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	adaHash, admin := lookup("ada")
	hash := adaHash
	if !admin {
		t.Error("admin is the default")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("s3cret")) != nil {
		t.Error("stored hash does not verify against the password given")
	}
	if *prompts != 0 {
		t.Error("-p was given; the prompt should not run")
	}

	// No -p: the password comes from the prompt. No -db: PSMITH_DSN.
	t.Setenv("PSMITH_DSN", dsn)
	stdout.Reset()
	if code := useraddCmd(t.Context(), []string{"-u", "bob", "-no-admin"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if stdout.String() != "created user \"bob\"\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	hash, admin = lookup("bob")
	if admin {
		t.Error("-no-admin created an admin")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("from-prompt")) != nil {
		t.Error("stored hash does not verify against the prompted password")
	}
	if *prompts != 1 {
		t.Errorf("prompted %d times, want 1", *prompts)
	}

	// DATABASE_URL is consulted once PSMITH_DSN is empty.
	t.Setenv("PSMITH_DSN", "")
	t.Setenv("DATABASE_URL", dsn)
	stdout.Reset()
	if code := useraddCmd(t.Context(), []string{"-u", "cy", "-p", "x", "-admin=false"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if _, admin := lookup("cy"); admin || stdout.String() != "created user \"cy\"\n" {
		t.Errorf("-admin=false: admin %v, stdout %q", admin, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := useraddCmd(t.Context(), []string{"-u", "ada", "-p", "other", "-db", dsn}, &stdout, &stderr); code != 1 {
		t.Errorf("duplicate username: exit %d, want 1", code)
	}
	if stderr.String() != "psmith useradd: user \"ada\" already exists\n" || stdout.Len() != 0 {
		t.Errorf("duplicate: stdout %q stderr %q", stdout.String(), stderr.String())
	}
	if h, _ := lookup("ada"); h != adaHash {
		t.Error("the duplicate attempt replaced the existing user's password")
	}
}

func TestUseraddCmd_Rejections(t *testing.T) {
	clearDSNEnv(t)
	const nowhere = "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2"
	for _, c := range []struct {
		name       string
		args       []string
		promptPW   string
		promptErr  error
		wantCode   int
		wantStderr string
	}{
		{"no username", []string{"-p", "x"}, "", nil, 2, "psmith useradd: -u <username> is required\nUsage: psmith useradd [flags]"},
		{"blank username", []string{"-u", "  ", "-p", "x"}, "", nil, 2, "psmith useradd: -u <username> is required\n"},
		{"bad flag", []string{"-wat"}, "", nil, 2, "flag provided but not defined: -wat\nUsage: psmith useradd [flags]"},
		{"prompt fails", []string{"-u", "ada"}, "", errors.New("not a terminal"), 1, "psmith useradd: read password: not a terminal\n"},
		{"empty password", []string{"-u", "ada"}, "", nil, 1, "psmith useradd: empty password rejected\n"},
		{"malformed dsn", []string{"-u", "ada", "-p", "x", "-db", "postgres://u:p@host:notaport/db"}, "", nil, 1, "psmith useradd: connect to database: "},
		{"unreachable database", []string{"-u", "ada", "-p", "x", "-db", nowhere}, "", nil, 1, "psmith useradd: create user: "},
		// No -db and nothing in the environment selects the built-in dev DSN.
		// The pool connects lazily and the hash fails first, so the dev
		// database is never touched.
		{"password too long for bcrypt", []string{"-u", "ada", "-p", strings.Repeat("p", 73)}, "", nil, 1, "psmith useradd: hash password: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubPassword(t, c.promptPW, c.promptErr)
			var stdout, stderr bytes.Buffer
			if code := useraddCmd(t.Context(), c.args, &stdout, &stderr); code != c.wantCode {
				t.Errorf("exit %d, want %d", code, c.wantCode)
			}
			if !strings.HasPrefix(stderr.String(), c.wantStderr) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), c.wantStderr)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing on failure", stdout.String())
			}
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("closed pipe") }

func TestReadLine(t *testing.T) {
	for in, want := range map[string]string{
		"hunter2\n":   "hunter2",
		"hunter2\r\n": "hunter2",
		"no newline":  "no newline",
		" spaced \n":  " spaced ",
		"":            "",
	} {
		got, err := readLine(strings.NewReader(in))
		if err != nil || got != want {
			t.Errorf("readLine(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := readLine(failingReader{}); err == nil {
		t.Error("a read error should surface")
	}
}

func TestReadPasswordFrom(t *testing.T) {
	noTTY := func() (*os.File, error) { return nil, errors.New("no controlling terminal") }

	// Piped stdin, no terminal anywhere: the line is the password.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.WriteString("piped-secret\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if got, err := readPasswordFrom(noTTY, r); err != nil || got != "piped-secret" {
		t.Errorf("piped stdin: got %q, %v", got, err)
	}

	// A "tty" that is not a terminal: the prompt is written to it, and the
	// no-echo read refuses rather than reading a visible password.
	path := filepath.Join(t.TempDir(), "tty")
	notATerminal := func() (*os.File, error) { return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) }
	if got, err := readPasswordFrom(notATerminal, r); err == nil || got != "" {
		t.Errorf("non-terminal tty: got %q, %v; want an error and no password", got, err)
	}
	prompt, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(prompt) != "password: \n" {
		t.Errorf("wrote %q to the tty, want the prompt and a closing newline", prompt)
	}
}
