package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const txScopeKey = "common.txScope"

type txState uint8

const (
	txOpen txState = iota
	txCommitted
	txRolledBack
)

type txScope struct {
	closed bool
	txs    []*Tx
}

var txRegistry = struct {
	sync.Mutex
	closing bool
	active  map[*Tx]struct{}
}{active: make(map[*Tx]struct{})}

type txPath struct {
	path string
	copy string
}

// Tx holds the file snapshots for a request. The registry protects request scope
// and path reservations. The transaction mutex serializes action and finalization.
type Tx struct {
	mu       sync.Mutex
	state    txState
	scope    *txScope
	ctx      context.Context
	cancel   context.CancelFunc
	paths    []txPath
	dir      string
	callSite string
}

// NewTx snapshots files before running action. The caller must finalize a
// successful transaction before the request ends.
func NewTx(c *gin.Context, files []string, action func(context.Context) error, timeout time.Duration) (*Tx, error) {
	value, ok := c.Get(txScopeKey)
	if !ok {
		return nil, errors.New("NewTx requires TxGuard")
	}
	paths, err := txPaths(files)
	if err != nil {
		return nil, err
	}

	_, file, line, _ := runtime.Caller(1)
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Request.Context()))
	tx := &Tx{
		scope: value.(*txScope), ctx: ctx, cancel: cancel, paths: paths,
		callSite: fmt.Sprintf("%s:%d", file, line),
	}
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err := tx.reserve(); err != nil {
		cancel()
		return nil, err
	}

	err = tx.snapshot()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		tx.finish(txRolledBack, true)
		return nil, err
	}
	if err := runTxAction(ctx, action, timeout); err != nil {
		return nil, errors.Join(err, tx.restore())
	}
	return tx, nil
}

func (tx *Tx) reserve() error {
	txRegistry.Lock()
	defer txRegistry.Unlock()
	if txRegistry.closing || tx.scope.closed {
		return errors.New("cannot start transaction after request or server shutdown")
	}
	for other := range txRegistry.active {
		for _, entry := range tx.paths {
			for i := range other.paths {
				occupied := other.paths[i].path
				if txContains(entry.path, occupied) || txContains(occupied, entry.path) {
					return fmt.Errorf("transaction path %q conflicts with %q", entry.path, occupied)
				}
			}
		}
	}
	txRegistry.active[tx] = struct{}{}
	tx.scope.txs = append(tx.scope.txs, tx)
	return nil
}

func (tx *Tx) snapshot() error {
	dir, err := os.MkdirTemp("", "wsb-tx-")
	if err != nil {
		return err
	}
	tx.dir = dir
	tempPath, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for i := range tx.paths {
		entry := &tx.paths[i]
		if txContains(entry.path, tempPath) {
			return fmt.Errorf("transaction path %q contains its snapshot directory", entry.path)
		}
		info, err := os.Lstat(entry.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		entry.copy = filepath.Join(dir, strconv.Itoa(i))
		if err := copyTxPath(entry.path, entry.copy, info); err != nil {
			return err
		}
	}
	return nil
}

func runTxAction(parent context.Context, action func(context.Context) error, timeout time.Duration) (err error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	defer func() {
		finished := time.Now()
		if p := recover(); p != nil {
			if cause, ok := p.(error); ok {
				err = fmt.Errorf("transaction action panicked: %w", cause)
			} else {
				err = fmt.Errorf("transaction action panicked: %v", p)
			}
		}
		ctxErr := ctx.Err()
		if ctxErr == nil && !finished.Before(deadline) {
			ctxErr = context.DeadlineExceeded
		}
		if ctxErr != nil {
			err = errors.Join(err, ctxErr)
		}
	}()
	return action(ctx)
}

// Commit keeps the changes and discards the snapshots.
func (tx *Tx) Commit() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.state != txOpen {
		return errors.New("cannot commit a completed transaction")
	}
	txRegistry.Lock()
	closing := txRegistry.closing || tx.scope.closed
	txRegistry.Unlock()
	if closing {
		return errors.New("cannot commit transaction after request or server shutdown")
	}
	tx.finish(txCommitted, true)
	return nil
}

// Rollback restores the snapshots. An attempted rollback is terminal even if
// restoration fails. In that case the snapshots are kept for manual recovery.
func (tx *Tx) Rollback() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	switch tx.state {
	case txCommitted:
		return errors.New("cannot roll back a committed transaction")
	case txRolledBack:
		return nil
	}
	return tx.restore()
}

func (tx *Tx) restore() error {
	var restoreErr error
	for _, entry := range tx.paths {
		if err := entry.restore(); err != nil {
			restoreErr = errors.Join(restoreErr, fmt.Errorf("restore %q: %w", entry.path, err))
		}
	}
	if restoreErr != nil {
		LogError(tx.ctx, fmt.Sprintf("transaction rollback failed, snapshots retained at %s: %v", tx.dir, restoreErr))
	}
	tx.finish(txRolledBack, restoreErr == nil)
	return restoreErr
}

func (entry txPath) restore() error {
	if entry.copy == "" {
		return os.RemoveAll(entry.path)
	}
	info, err := os.Lstat(entry.copy)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(entry.path); err != nil {
		return err
	}
	return copyTxPath(entry.copy, entry.path, info)
}

func (tx *Tx) finish(state txState, clean bool) {
	tx.state = state
	tx.cancel()
	if clean && tx.dir != "" {
		if err := os.RemoveAll(tx.dir); err != nil {
			LogError(tx.ctx, fmt.Sprintf("transaction snapshot cleanup failed at %s: %v", tx.dir, err))
		}
	}
	txRegistry.Lock()
	delete(txRegistry.active, tx)
	txRegistry.Unlock()
}

func (tx *Tx) rollbackOpen() bool {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.state != txOpen {
		return false
	}
	_ = tx.restore()
	return true
}

// TxGuard rolls back unfinalized transactions before the outer recovery runs.
func TxGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		scope := &txScope{}
		c.Set(txScopeKey, scope)
		defer func() {
			handlerPanic := recover()
			txRegistry.Lock()
			scope.closed = true
			for _, tx := range scope.txs {
				tx.cancel()
			}
			txRegistry.Unlock()

			var callSites []string
			for i := len(scope.txs) - 1; i >= 0; i-- {
				tx := scope.txs[i]
				if tx.rollbackOpen() {
					callSites = append(callSites, tx.callSite)
				}
			}
			if handlerPanic != nil {
				panic(handlerPanic)
			}
			if len(callSites) > 0 {
				panic("unfinalized NewTx at " + strings.Join(callSites, ", "))
			}
		}()
		c.Next()
	}
}

// RollbackOpenTxs stops accepting transactions and restores those still open.
func RollbackOpenTxs() {
	txRegistry.Lock()
	txRegistry.closing = true
	active := make([]*Tx, 0, len(txRegistry.active))
	for tx := range txRegistry.active {
		tx.cancel()
		active = append(active, tx)
	}
	txRegistry.Unlock()

	for _, tx := range active {
		tx.rollbackOpen()
	}
}

func txPaths(files []string) ([]txPath, error) {
	var paths []txPath
	for _, file := range files {
		if file == "" {
			return nil, errors.New("empty transaction path")
		}
		path, err := filepath.Abs(file)
		if err != nil {
			return nil, err
		}
		covered := false
		for _, other := range paths {
			if txContains(other.path, path) {
				covered = true
				break
			}
		}
		if !covered {
			kept := paths[:0]
			for _, other := range paths {
				if !txContains(path, other.path) {
					kept = append(kept, other)
				}
			}
			paths = append(kept, txPath{path: path})
		}
	}
	return paths, nil
}

func txContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func copyTxPath(src, dst string, info os.FileInfo) error {
	mode := info.Mode()
	switch {
	case mode.IsDir():
		if err := os.Mkdir(dst, 0700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child, err := entry.Info()
			if err != nil {
				return err
			}
			if err := copyTxPath(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), child); err != nil {
				return err
			}
		}
	case mode.IsRegular():
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	default:
		return fmt.Errorf("cannot snapshot %q with mode %s", src, mode)
	}
	return os.Chmod(dst, mode)
}
