package common

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func txRequest(handler gin.HandlerFunc, middleware ...gin.HandlerFunc) *httptest.ResponseRecorder {
	router := gin.New()
	router.Use(middleware...)
	router.GET("/", handler)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	return response
}

func txRecovery(c *gin.Context, _ any) {
	c.AbortWithStatus(http.StatusInternalServerError)
}

func putTxFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkTxFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s: got %q, %v; want %q", path, data, err, want)
	}
}

func TestTxRollbackRestoresFilesAndDirectories(t *testing.T) {
	root := t.TempDir()
	changed := filepath.Join(root, "changed")
	deleted := filepath.Join(root, "deleted")
	added := filepath.Join(root, "added")
	unlisted := filepath.Join(root, "unlisted")
	if err := os.Mkdir(deleted, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(deleted, "child")
	putTxFile(t, changed, "before")
	putTxFile(t, child, "saved")
	txRequest(func(c *gin.Context) {
		tx, err := NewTx(c, []string{changed, child, deleted, added}, func(context.Context) error {
			putTxFile(t, changed, "after")
			putTxFile(t, added, "new")
			putTxFile(t, unlisted, "untouched by rollback")
			return os.RemoveAll(deleted)
		}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		checkTxFile(t, changed, "after")
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		checkTxFile(t, changed, "before")
		checkTxFile(t, child, "saved")
		checkTxFile(t, unlisted, "untouched by rollback")
		if _, err := os.Lstat(added); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("added file: %v", err)
		}
		putTxFile(t, changed, "after rollback")
		if err := tx.Rollback(); err != nil || tx.Commit() == nil {
			t.Fatalf("invalid state after rollback: %v", err)
		}
		checkTxFile(t, changed, "after rollback")
	}, TxGuard())
}

func TestTxActionFailureRestoresFiles(t *testing.T) {
	actionErr := errors.New("action failed")
	for _, test := range []struct {
		name string
		want error
		end  func(context.Context) error
	}{
		{"error", actionErr, func(context.Context) error { return actionErr }},
		{"panic", actionErr, func(context.Context) error { panic(actionErr) }},
		{"timeout with error", context.DeadlineExceeded, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
		{"timeout with nil", context.DeadlineExceeded, func(ctx context.Context) error { <-ctx.Done(); return nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			putTxFile(t, path, "before")
			txRequest(func(c *gin.Context) {
				timeout := time.Second
				if test.want == context.DeadlineExceeded {
					timeout = 10 * time.Millisecond
				}
				tx, err := NewTx(c, []string{path}, func(ctx context.Context) error {
					putTxFile(t, path, "after")
					err := test.end(ctx)
					if test.want == context.DeadlineExceeded {
						// A late write must also be rolled back.
						putTxFile(t, path, "after cancellation")
					}
					return err
				}, timeout)
				if tx != nil || !errors.Is(err, test.want) {
					t.Fatalf("tx=%v err=%v; want %v", tx, err, test.want)
				}
				checkTxFile(t, path, "before")
			}, TxGuard())
		})
	}
}

func TestTxCopyFailureSkipsAction(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file")
	putTxFile(t, path, "saved")
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	blocked := filepath.Join(root, "blocked")
	putTxFile(t, blocked, "file in place of a parent directory")
	txRequest(func(c *gin.Context) {
		tx, err := NewTx(c, []string{path, filepath.Join(blocked, "child")}, func(context.Context) error {
			t.Error("action ran with an unavailable source")
			return nil
		}, time.Second)
		if tx != nil || err == nil {
			t.Fatalf("tx=%v err=%v", tx, err)
		}
		checkTxFile(t, path, "saved")
	}, TxGuard())
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("partial snapshots remained: %v, %v", entries, err)
	}
}

func TestTxConflictsAndCommit(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file")
	putTxFile(t, path, "before")
	response := txRequest(func(c *gin.Context) {
		tx, err := NewTx(c, []string{path}, func(context.Context) error {
			putTxFile(t, path, "committed")
			return nil
		}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for _, occupied := range []string{path, dir, filepath.Join(path, "child")} {
			txRequest(func(other *gin.Context) {
				conflict, err := NewTx(other, []string{occupied}, func(context.Context) error {
					t.Error("conflicting action ran")
					return nil
				}, time.Second)
				if conflict != nil || err == nil {
					t.Fatalf("accepted conflicting path %s", occupied)
				}
			}, TxGuard())
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err == nil {
			t.Fatal("rollback after commit succeeded")
		}
		c.Status(http.StatusNoContent)
	}, gin.CustomRecovery(txRecovery), TxGuard())
	if response.Code != http.StatusNoContent {
		t.Fatalf("status=%d", response.Code)
	}
	checkTxFile(t, path, "committed")
}

func TestTxGuardRollsBackBeforeRecovery(t *testing.T) {
	for _, panics := range []bool{false, true} {
		name := "missing commit"
		if panics {
			name = "handler panic"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			putTxFile(t, path, "before")
			original := errors.New("handler panicked")
			var callSite string
			var tx *Tx
			response := txRequest(func(c *gin.Context) {
				_, file, line, _ := runtime.Caller(0)
				var err error
				tx, err = NewTx(c, []string{path}, func(context.Context) error {
					putTxFile(t, path, "after")
					return nil
				}, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				callSite = file + ":" + fmt.Sprint(line+2)
				if panics {
					panic(original)
				}
			}, gin.CustomRecovery(func(c *gin.Context, recovered any) {
				checkTxFile(t, path, "before")
				if panics {
					if recovered != original {
						t.Errorf("got panic %v, want %v", recovered, original)
					}
				} else if !strings.Contains(fmt.Sprint(recovered), callSite) {
					t.Errorf("panic %v does not contain %s", recovered, callSite)
				}
				txRecovery(c, recovered)
			}), TxGuard())
			if response.Code != http.StatusInternalServerError || tx.Commit() == nil || tx.Rollback() != nil {
				t.Fatalf("status=%d or unexpected state after request", response.Code)
			}
		})
	}
}

func TestTxRequiresGuard(t *testing.T) {
	txRequest(func(c *gin.Context) {
		tx, err := NewTx(c, nil, func(context.Context) error {
			t.Error("action ran without TxGuard")
			return nil
		}, time.Second)
		if tx != nil || err == nil {
			t.Fatalf("tx=%v err=%v", tx, err)
		}
	})
}

func TestTxRollbackFailureRetainsSnapshot(t *testing.T) {
	root := t.TempDir()
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	parent := filepath.Join(root, "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "file")
	putTxFile(t, path, "saved")
	other := filepath.Join(root, "other")
	putTxFile(t, other, "before")

	txRequest(func(c *gin.Context) {
		tx, err := NewTx(c, []string{path, other}, func(context.Context) error {
			putTxFile(t, other, "after")
			return os.RemoveAll(parent)
		}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err == nil {
			t.Fatal("expected restoration to fail with the unlisted parent gone")
		}
		checkTxFile(t, other, "before")
		if tx.Commit() == nil || tx.Rollback() != nil {
			t.Fatal("failed rollback must finalize the transaction")
		}
	}, TxGuard())

	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 1 {
		t.Fatalf("retained snapshots: %v, %v", entries, err)
	}
	checkTxFile(t, filepath.Join(temp, entries[0].Name(), "0"), "saved")
}

func TestTxGuardRollsBackInReverseOrder(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	var wantSites string
	create := func(path string) func(context.Context) error {
		return func(context.Context) error { return os.WriteFile(path, []byte("new"), 0600) }
	}
	txRequest(func(c *gin.Context) {
		_, file, firstLine, _ := runtime.Caller(0)
		_, err := NewTx(c, []string{first}, create(first), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _, secondLine, _ := runtime.Caller(0)
		_, err = NewTx(c, []string{second}, create(second), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		wantSites = fmt.Sprintf("%s:%d, %s:%d", file, secondLine+1, file, firstLine+1)
	}, gin.CustomRecovery(func(c *gin.Context, p any) {
		if wantSites == "" || !strings.Contains(fmt.Sprint(p), wantSites) {
			t.Errorf("unexpected panic: %v", p)
		}
		for _, path := range []string{first, second} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("path after guard rollback: %v", err)
			}
		}
		txRecovery(c, p)
	}), TxGuard())
}

func TestTxShutdownCancelsActionAndRestoresOpenTransactions(t *testing.T) {
	t.Cleanup(func() {
		txRegistry.Lock()
		txRegistry.closing = false
		txRegistry.Unlock()
	})
	dir := t.TempDir()
	openPath := filepath.Join(dir, "open")
	runningPath := filepath.Join(dir, "running")
	putTxFile(t, openPath, "before")
	putTxFile(t, runningPath, "before")
	errCh := make(chan error, 1)
	started := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	done := make(chan struct{})
	txRequest(func(c *gin.Context) {
		open, err := NewTx(c, []string{openPath}, func(context.Context) error {
			return os.WriteFile(openPath, []byte("after"), 0600)
		}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(finished)
			_, err := NewTx(c, []string{runningPath}, func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				close(cancelled)
				<-release
				return os.WriteFile(runningPath, []byte("after cancellation"), 0600)
			}, time.Minute)
			errCh <- err
		}()
		select {
		case <-started:
		case err := <-errCh:
			t.Fatalf("action failed to start: %v", err)
		}

		go func() {
			RollbackOpenTxs()
			close(done)
		}()
		select {
		case <-cancelled:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("shutdown failed to cancel the action")
		}
		select {
		case <-done:
			close(release)
			t.Fatal("shutdown returned before the action did")
		default:
		}
		close(release)
		<-finished
		<-done
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("active action: %v", err)
		}
		if open.Commit() == nil || open.Rollback() != nil {
			t.Fatal("shutdown did not finalize the open transaction")
		}
		checkTxFile(t, openPath, "before")
		checkTxFile(t, runningPath, "before")
	}, TxGuard())
}

func TestTxActionSurvivesRequestCancellation(t *testing.T) {
	type requestKey struct{}
	path := filepath.Join(t.TempDir(), "file")
	putTxFile(t, path, "before")
	txRequest(func(c *gin.Context) {
		request, cancel := context.WithCancel(context.WithValue(c.Request.Context(), requestKey{}, "request value"))
		defer cancel()
		c.Request = c.Request.WithContext(request)

		tx, err := NewTx(c, []string{path}, func(ctx context.Context) error {
			cancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			if value := ctx.Value(requestKey{}); value != "request value" {
				t.Errorf("action context lost request value: %v", value)
			}
			return os.WriteFile(path, []byte("committed"), 0600)
		}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}, TxGuard())
	checkTxFile(t, path, "committed")
}
