package store

import (
	"context"
	"errors"
	"strconv"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

type CollectionRequest struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

func (s *Store) RequestCollection(ctx context.Context, actor domain.Actor) (CollectionRequest, error) {
	request := CollectionRequest{Status: "pending"}
	err := transaction(ctx, s.Pool, stateLock, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id FROM quota_collection_requests WHERE status='pending'`).Scan(&request.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `INSERT INTO quota_collection_requests DEFAULT VALUES RETURNING id`).Scan(&request.ID)
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, actor, "request_collection", strconv.FormatInt(request.ID, 10))
	})
	return request, databaseError(err)
}

func (s *Store) CollectionRequest(ctx context.Context, id int64) (CollectionRequest, error) {
	request := CollectionRequest{ID: id}
	err := s.Pool.QueryRow(ctx, `SELECT status,error FROM quota_collection_requests WHERE id=$1`, id).
		Scan(&request.Status, &request.Error)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.ErrNotFound
	}
	return request, err
}

func completeCollectionRequest(ctx context.Context, tx pgx.Tx, id int64, status, reason string) error {
	if id == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE quota_collection_requests SET status=$2,error=$3 WHERE id=$1 AND status='pending'`, id, status, reason)
	return err
}
