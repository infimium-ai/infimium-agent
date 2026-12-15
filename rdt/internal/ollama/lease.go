package ollama

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type LeaseInfo struct {
	QueueWaitMs int64
}

type LeaseOptions struct {
	Path   string
	PollMs int
}

func defaultLeasePath() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("infimium-runtime-%d-v1.db", os.Getuid()))
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || !errors.Is(err, syscall.ESRCH)
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "sqlite_locked") || strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked")
}

func retryBusy(ctx context.Context, pollMs int, fn func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn()
		if err == nil {
			return nil
		}
		if !isSQLiteBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(pollMs) * time.Millisecond):
		}
	}
}

// WithInferenceLease coordinates CLI/dashboard processes using a SQLite transaction lock.
func WithInferenceLease[T any](ctx context.Context, runtimeName string, run func(LeaseInfo) (T, error), opts ...LeaseOptions) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	path := defaultLeasePath()
	pollMs := 50
	if len(opts) > 0 {
		if opts[0].Path != "" {
			path = opts[0].Path
		}
		if opts[0].PollMs > 0 {
			pollMs = opts[0].PollMs
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return zero, err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	// Ensure file exists and tighten permissions to 0600
	if _, err := db.Exec(`PRAGMA busy_timeout=1000`); err != nil {
		return zero, err
	}
	_ = os.Chmod(path, 0o600)

	token := uuid.NewString()
	started := time.Now().UnixMilli()
	acquired := false

	err = retryBusy(ctx, pollMs, func() error {
		_, err := db.Exec(`CREATE TABLE IF NOT EXISTS inference_owners(runtime TEXT PRIMARY KEY,token TEXT NOT NULL,pid INTEGER NOT NULL,started_at INTEGER NOT NULL)`)
		return err
	})
	if err != nil {
		return zero, err
	}

	defer func() {
		if !acquired {
			return
		}
		relCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = retryBusy(relCtx, pollMs, func() error {
			_, err := db.Exec(`DELETE FROM inference_owners WHERE runtime=? AND token=?`, runtimeName, token)
			return err
		})
	}()

	for !acquired {
		err = retryBusy(ctx, pollMs, func() error {
			if _, err := db.Exec(`BEGIN IMMEDIATE`); err != nil {
				return err
			}
			committed := false
			defer func() {
				if !committed {
					_, _ = db.Exec(`ROLLBACK`)
				}
			}()
			var ownerToken string
			var ownerPID int
			qErr := db.QueryRow(`SELECT token,pid FROM inference_owners WHERE runtime=?`, runtimeName).Scan(&ownerToken, &ownerPID)
			won := false
			if errors.Is(qErr, sql.ErrNoRows) || (qErr == nil && !pidAlive(ownerPID)) {
				if _, err := db.Exec(`DELETE FROM inference_owners WHERE runtime=?`, runtimeName); err != nil {
					return err
				}
				if _, err := db.Exec(`INSERT INTO inference_owners VALUES(?,?,?,?)`, runtimeName, token, os.Getpid(), time.Now().UnixMilli()); err != nil {
					return err
				}
				won = true
			} else if qErr != nil {
				return qErr
			}
			if _, err := db.Exec(`COMMIT`); err != nil {
				return err
			}
			committed = true
			acquired = won
			return nil
		})
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return zero, fmt.Errorf("Local inference runtime is busy in another Infimium process. The shared call deadline expired while queued; no model verdict was accepted.: %w", err)
			}
			return zero, err
		}
		if !acquired {
			select {
			case <-ctx.Done():
				return zero, fmt.Errorf("Local inference runtime is busy in another Infimium process. The shared call deadline expired while queued; no model verdict was accepted.: %w", ctx.Err())
			case <-time.After(time.Duration(pollMs) * time.Millisecond):
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}
	return run(LeaseInfo{QueueWaitMs: time.Now().UnixMilli() - started})
}
