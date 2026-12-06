package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	migrationLock  int64 = 81542001
	stateLock      int64 = 81542002
	CollectionLock int64 = 81542003
	DeliveryLock   int64 = 81542004
)

type Store struct {
	Pool             *pgxpool.Pool
	CollectInterval  time.Duration
	StaleAfter       time.Duration
	PoolProvisioning bool
	WebhookKey       string
}

type DB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	return transaction(ctx, db, migrationLock, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS quota_migrations (
			filename text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()
		)`)
		if err != nil {
			return err
		}
		entries, err := migrations.ReadDir("migrations")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			var applied bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM quota_migrations WHERE filename=$1)`, name).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			sql, err := migrations.ReadFile("migrations/" + name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("apply migration %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO quota_migrations(filename) VALUES ($1)`, name); err != nil {
				return err
			}
		}
		return nil
	})
}

func transaction(ctx context.Context, db DB, lock int64, action func(pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lock); err != nil {
		return err
	}
	if err := action(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// WithLock pins the PostgreSQL session for the duration of one worker pass.
func (s *Store) WithLock(ctx context.Context, key int64, action func(DB) error) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	locked := false
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&locked); err != nil {
		// Failure after dispatch leaves the acquisition result uncertain.
		discard(conn)
		return err
	}
	if !locked {
		return nil
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var released bool
		err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock($1)`, key).Scan(&released)
		if err != nil || !released {
			discard(conn)
		}
	}()
	return action(conn)
}

func discard(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Hijack().Close(ctx); err != nil {
		slog.Warn("closing worker database connection failed")
	}
}

func databaseError(err error) error {
	var databaseErr *pgconn.PgError
	if errors.As(err, &databaseErr) && databaseErr.Code == "23505" {
		if databaseErr.ConstraintName == "quota_admin_audit_request_id_key" {
			return domain.ErrReplay
		}
		return domain.ErrConflict
	}
	return err
}

func audit(ctx context.Context, tx pgx.Tx, actor domain.Actor, action, target string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO quota_admin_audit(caller, oidc_issuer, oidc_subject, session_id, request_id, action, target)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, actor.Caller, actor.Issuer, actor.Subject, actor.SessionID, actor.RequestID, action, target)
	return err
}
