package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go-backend/common"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func updateTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
}

func checkUpdateTestFile(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s: got %q, %v; want %q", path, got, err, want)
	}
}

func TestApplyUpdateRestoresOnRenameFailureAndSupportsTwoUpdates(t *testing.T) {
	dir := t.TempDir()
	executable, staged := filepath.Join(dir, "main.exe"), filepath.Join(dir, "download.exe")
	unrelated := filepath.Join(dir, "unrelated.bk")
	updateTestFile(t, executable, "original")
	updateTestFile(t, unrelated, "keep")

	if err := applyUpdate(executable, staged, "v1.0.1", updateState{}); err == nil {
		t.Fatal("expected missing replacement to fail")
	}
	checkUpdateTestFile(t, executable, "original")

	var state updateState
	firstBackup := ""
	for _, update := range []struct{ tag, content, oldContent string }{
		{"v1.0.1", "first", "original"},
		{"v1.0.2", "second", "first"},
	} {
		updateTestFile(t, staged, update.content)
		if err := applyUpdate(executable, staged, update.tag, state); err != nil {
			t.Fatal(err)
		}
		var err error
		state, err = readUpdateState(executable)
		if err != nil {
			t.Fatal(err)
		}
		if state.InstalledVersion != update.tag || !state.skips(update.tag) || state.skips("v1.0.3") {
			t.Fatalf("unexpected state: %+v", state)
		}
		checkUpdateTestFile(t, executable, update.content)
		checkUpdateTestFile(t, filepath.Join(dir, state.BackupFile), update.oldContent)
		if firstBackup == "" {
			firstBackup = state.BackupFile
		} else if state.BackupFile == firstBackup {
			t.Fatal("second update reused the first backup")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, firstBackup)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous backup should be removed, got %v", err)
	}
	checkUpdateTestFile(t, unrelated, "keep")
}

func TestApplyUpdateSkipsBackupOutsideExecutableDir(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "backend")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	executable, staged := filepath.Join(dir, "main.exe"), filepath.Join(dir, "download.exe")
	outsideBackup := filepath.Join(parent, "previous.bk")
	updateTestFile(t, executable, "original")
	updateTestFile(t, staged, "new")
	updateTestFile(t, outsideBackup, "keep")

	state := updateState{BackupFile: filepath.Join("..", "previous.bk")}
	if err := applyUpdate(executable, staged, "v1.0.1", state); err != nil {
		t.Fatal(err)
	}
	checkUpdateTestFile(t, outsideBackup, "keep")
}

func TestRollbackErrorNamesBackupPath(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "main.exe")
	updateTestFile(t, executable, "new")
	state := updateState{InstalledVersion: "v1.0.1", BackupFile: "missing.bk"}
	if err := state.save(executable); err != nil {
		t.Fatal(err)
	}
	if err := rollbackUpdate(executable); err == nil || !strings.Contains(err.Error(), "restore backup "+filepath.Join(dir, state.BackupFile)) {
		t.Fatalf("expected error naming the full backup path, got %v", err)
	}
	checkUpdateTestFile(t, executable, "new")
}

type updaterTestTransport func(*http.Request) (*http.Response, error)

func (f updaterTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDownloadUpdateOverwritesStagingFileAndCleansUpOnCancellation(t *testing.T) {
	const payload = "replacement"
	transport := http.DefaultTransport
	http.DefaultTransport = updaterTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(payload)),
		}, nil
	})
	defer func() { http.DefaultTransport = transport }()

	logDir := *common.LogDir
	*common.LogDir = t.TempDir()
	defer func() { *common.LogDir = logDir }()
	logger, err := common.NewSysLogger("test-updater-download", nil, 50000)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()

	dir := t.TempDir()
	staged := filepath.Join(dir, "main_new.exe")
	updateTestFile(t, staged, "partial download with trailing contents")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	err = downloadAndApplyUpdate(ctx, "https://example.invalid/main.exe", hash, dir, logger, func(path string) error {
		if path != staged {
			t.Fatalf("staged at %q, want %q", path, staged)
		}
		checkUpdateTestFile(t, path, payload)
		return waitForUpdateIdle(ctx, func() bool {
			cancel()
			return true
		}, time.Hour)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file should be removed, got %v", err)
	}
}

func TestUpdateLauncherExitAndRollback(t *testing.T) {
	type childResult struct {
		code     int
		lifetime time.Duration
	}
	tests := []struct {
		name       string
		children   []childResult
		interrupt  bool
		startFails bool
		rollback   bool
		wantCode   int
	}{
		{name: "ordinary exit", children: []childResult{{17, 0}}, wantCode: 17},
		{name: "updated process exits quickly", children: []childResult{{42, 0}, {0, 0}, {9, 0}}, rollback: true, wantCode: 9},
		{name: "updated process fails to start", children: []childResult{{42, 0}, {1, 0}, {9, 0}}, startFails: true, rollback: true, wantCode: 9},
		{name: "successive updates", children: []childResult{{42, 0}, {42, 0}, {12, time.Minute}}, wantCode: 12},
		{name: "one minute boundary", children: []childResult{{42, 0}, {8, time.Minute}}, wantCode: 8},
		{name: "over one minute", children: []childResult{{42, 0}, {7, time.Minute + time.Second}}, wantCode: 7},
		{name: "launcher signalled", children: []childResult{{42, 0}, {0, 0}}, interrupt: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			executable, staged := filepath.Join(dir, "main.exe"), filepath.Join(dir, "download.exe")
			updateTestFile(t, executable, "old")
			updateTestFile(t, staged, "new")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			code := runUpdateLauncher(ctx, executable, func(ctx context.Context, path string) (int, time.Duration) {
				if path != executable || calls >= len(tt.children) {
					t.Fatalf("unexpected spawn %d at %q", calls+1, path)
				}
				result := tt.children[calls]
				calls++
				if calls == 1 && result.code == 42 {
					if err := applyUpdate(executable, staged, "v1.2.3", updateState{}); err != nil {
						t.Fatal(err)
					}
				}
				if calls == 2 && tt.interrupt {
					cancel()
				}
				if calls == 2 && tt.startFails {
					if err := os.Remove(executable); err != nil {
						t.Fatal(err)
					}
					return runUpdateChild(ctx, path)
				}
				if calls == 3 && tt.rollback {
					checkUpdateTestFile(t, path, "old")
				}
				return result.code, result.lifetime
			})
			if code != tt.wantCode || calls != len(tt.children) {
				t.Fatalf("got code %d after %d starts, want code %d after %d starts", code, calls, tt.wantCode, len(tt.children))
			}
			state, err := readUpdateState(executable)
			if err != nil {
				t.Fatal(err)
			}
			if tt.rollback {
				if state.BadVersion != "v1.2.3" || !state.skips("V1.2.3") || state.skips("v1.2.4") {
					t.Fatalf("unexpected rollback state: %+v", state)
				}
			} else if state.BadVersion != "" {
				t.Fatalf("unexpected rollback: %+v", state)
			}
		})
	}
}

func TestWaitForUpdateIdle(t *testing.T) {
	for _, kind := range []string{"running server", "active installation"} {
		t.Run(kind, func(t *testing.T) {
			mgr := &ServerManager{servers: map[string]*Server{}}
			var done chan struct{}
			if kind == "running server" {
				mgr.servers["server"] = &Server{running: true}
			} else {
				done = make(chan struct{})
				modpackSessions.Lock()
				modpackSessions.items[t.Name()] = &ModpackSession{done: done}
				modpackSessions.Unlock()
				t.Cleanup(func() {
					modpackSessions.Lock()
					delete(modpackSessions.items, t.Name())
					modpackSessions.Unlock()
				})
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			checks := 0
			err := waitForUpdateIdle(ctx, func() bool {
				checks++
				busy := mgr.HasRunningServers() || HasActiveInstalls()
				if checks == 1 {
					if !busy {
						t.Fatal("active work was not detected")
					}
					if done != nil {
						close(done)
					} else {
						mgr.servers["server"].running = false
					}
				}
				return busy
			}, time.Millisecond)
			if err != nil || checks != 2 {
				t.Fatalf("got %v after %d checks, want idle after two checks", err, checks)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForUpdateIdle(ctx, func() bool { return true }, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
}
