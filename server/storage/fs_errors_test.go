package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func newFS(t *testing.T) (*FS, string) {
	t.Helper()
	root := t.TempDir()
	fs, err := NewFS(root)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs, root
}

// lockDir strips a directory's permissions for the test and restores them
// afterwards so TempDir cleanup can remove it. Permission checks don't bind
// root, so these tests skip there.
func lockDir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-denied paths can't be provoked as root")
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestNewFS_RejectsUnusableDataDir(t *testing.T) {
	t.Parallel()
	if _, err := NewFS(""); err == nil || !strings.Contains(err.Error(), "dataDir is required") {
		t.Errorf("empty dataDir: err = %v", err)
	}

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := NewFS(missing); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing dataDir: err = %v", err)
	}
	if _, statErr := os.Stat(missing); !errors.Is(statErr, os.ErrNotExist) {
		t.Error("NewFS created the missing dataDir; provisioning it is the operator's job")
	}

	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := NewFS(file); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("file as dataDir: err = %v", err)
	}
}

func TestNewFS_CreatesPrivateFilesDir(t *testing.T) {
	t.Parallel()
	_, root := newFS(t)
	info, err := os.Stat(filepath.Join(root, "files"))
	if err != nil {
		t.Fatalf("files dir not created: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("files dir mode = %v, want a 0700 directory", info.Mode())
	}
}

func TestNewFS_FilesDirCannotBeCreated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lockDir(t, root, 0o500)
	if _, err := NewFS(root); err == nil || !strings.Contains(err.Error(), "create files dir") {
		t.Errorf("read-only dataDir: err = %v", err)
	}
}

func TestFS_Put_WritesPrivateFileAndLeavesNoTemp(t *testing.T) {
	t.Parallel()
	fs, root := newFS(t)
	uid := uuid.New()
	if err := fs.Put(context.Background(), uid, "abc", "text/plain", strings.NewReader("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	userDir := filepath.Join(root, "files", uid.String())
	dirInfo, err := os.Stat(userDir)
	if err != nil {
		t.Fatalf("stat user dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("user dir mode = %v, want 0700", dirInfo.Mode().Perm())
	}
	entries, err := os.ReadDir(userDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "abc" {
		t.Fatalf("user dir should hold only the blob, got %v", entries)
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("blob mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestFS_EmptySHAIsRejected(t *testing.T) {
	t.Parallel()
	fs, root := newFS(t)
	uid := uuid.New()
	ctx := context.Background()

	if err := fs.Put(ctx, uid, "", "text/plain", strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "empty sha256") {
		t.Errorf("Put: err = %v", err)
	}
	if _, err := fs.Get(ctx, uid, ""); err == nil || !strings.Contains(err.Error(), "empty sha256") {
		t.Errorf("Get: err = %v", err)
	}
	if err := fs.Delete(ctx, uid, ""); err == nil || !strings.Contains(err.Error(), "empty sha256") {
		t.Errorf("Delete: err = %v", err)
	}
	// An empty hash would otherwise address the per-user directory itself.
	if _, err := os.Stat(filepath.Join(root, "files", uid.String())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a rejected Put still created the user dir (stat err = %v)", err)
	}
}

func TestFS_CancelledContextDoesNothing(t *testing.T) {
	t.Parallel()
	fs, _ := newFS(t)
	uid := uuid.New()
	live := context.Background()
	if err := fs.Put(live, uid, "kept", "text/plain", strings.NewReader("still here")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	ctx, cancel := context.WithCancel(live)
	cancel()

	if err := fs.Put(ctx, uid, "new", "text/plain", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Errorf("Put: err = %v, want context.Canceled", err)
	}
	if _, err := fs.Get(ctx, uid, "kept"); !errors.Is(err, context.Canceled) {
		t.Errorf("Get: err = %v, want context.Canceled", err)
	}
	if err := fs.Delete(ctx, uid, "kept"); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete: err = %v, want context.Canceled", err)
	}

	if _, err := fs.Get(live, uid, "new"); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancelled Put wrote the blob anyway (err = %v)", err)
	}
	rc, err := fs.Get(live, uid, "kept")
	if err != nil {
		t.Fatalf("cancelled Delete removed the blob: %v", err)
	}
	rc.Close()
}

type failAfter struct {
	prefix io.Reader
	err    error
}

func (r *failAfter) Read(p []byte) (int, error) {
	n, err := r.prefix.Read(p)
	if err == io.EOF {
		return n, r.err
	}
	return n, err
}

// A reader that dies mid-upload must not leave a hash-named file behind: the
// next Put for that hash would take it for the finished blob and skip.
func TestFS_Put_FailedReadLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	fs, root := newFS(t)
	uid := uuid.New()
	ctx := context.Background()
	broken := &failAfter{prefix: strings.NewReader("partial"), err: errors.New("client hung up")}

	err := fs.Put(ctx, uid, "abc", "text/plain", broken)
	if err == nil || !strings.Contains(err.Error(), "write temp: client hung up") {
		t.Fatalf("Put: err = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "files", uid.String()))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("failed Put left files behind: %v", entries)
	}

	if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("complete")); err != nil {
		t.Fatalf("retry Put: %v", err)
	}
	rc, err := fs.Get(ctx, uid, "abc")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rc.Close()
	if got, _ := io.ReadAll(rc); string(got) != "complete" {
		t.Errorf("retry stored %q, want the full payload", got)
	}
}

func TestFS_Put_ExistingBlobDrainsTheReader(t *testing.T) {
	t.Parallel()
	fs, _ := newFS(t)
	uid := uuid.New()
	ctx := context.Background()
	if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("first")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	second := bytes.NewReader([]byte("second upload of the same hash"))
	if err := fs.Put(ctx, uid, "abc", "text/plain", second); err != nil {
		t.Fatalf("second Put: %v", err)
	}
	if second.Len() != 0 {
		t.Errorf("%d bytes left unread; upload handlers expect a read-through to EOF", second.Len())
	}
}

func TestFS_Put_UserDirBlockedByAFile(t *testing.T) {
	t.Parallel()
	fs, root := newFS(t)
	uid := uuid.New()
	if err := os.WriteFile(filepath.Join(root, "files", uid.String()), []byte("squatter"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	err := fs.Put(context.Background(), uid, "abc", "text/plain", strings.NewReader("x"))
	if err == nil || !strings.Contains(err.Error(), "mkdir user dir") {
		t.Errorf("Put: err = %v", err)
	}
}

func TestFS_PermissionFailuresAreReportedNotMaskedAsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("unsearchable user dir", func(t *testing.T) {
		t.Parallel()
		fs, root := newFS(t)
		uid := uuid.New()
		if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("x")); err != nil {
			t.Fatalf("Put: %v", err)
		}
		lockDir(t, filepath.Join(root, "files", uid.String()), 0o000)

		if _, err := fs.Get(ctx, uid, "abc"); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "storage/fs: open") {
			t.Errorf("Get: err = %v, want an open failure distinct from ErrNotFound", err)
		}
		if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("y")); err == nil || !strings.Contains(err.Error(), "stat dst") {
			t.Errorf("Put: err = %v, want a stat failure", err)
		}
	})

	t.Run("read-only user dir", func(t *testing.T) {
		t.Parallel()
		fs, root := newFS(t)
		uid := uuid.New()
		if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("x")); err != nil {
			t.Fatalf("Put: %v", err)
		}
		lockDir(t, filepath.Join(root, "files", uid.String()), 0o500)

		if err := fs.Put(ctx, uid, "other", "text/plain", strings.NewReader("y")); err == nil || !strings.Contains(err.Error(), "create temp") {
			t.Errorf("Put: err = %v, want a temp-file failure", err)
		}
		if err := fs.Delete(ctx, uid, "abc"); err == nil || !strings.Contains(err.Error(), "storage/fs: remove") {
			t.Errorf("Delete: err = %v, want a remove failure (only a missing object is silent)", err)
		}
		rc, err := fs.Get(ctx, uid, "abc")
		if err != nil {
			t.Fatalf("blob should have survived the failed Delete: %v", err)
		}
		rc.Close()
	})
}

func TestFS_Delete_RemovesTheBlob(t *testing.T) {
	t.Parallel()
	fs, _ := newFS(t)
	uid := uuid.New()
	ctx := context.Background()
	if err := fs.Put(ctx, uid, "abc", "text/plain", strings.NewReader("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := fs.Delete(ctx, uid, "abc"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := fs.Get(ctx, uid, "abc"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: err = %v, want ErrNotFound", err)
	}
}
