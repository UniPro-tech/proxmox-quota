package store

import (
	"context"
	"errors"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

// RecoverSending is called while holding the delivery lock. Attempts left in
// sending could have reached Discord before the previous process disconnected.
func (s *Store) RecoverSending(ctx context.Context, db DB, now time.Time) error {
	return transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `WITH recovered AS (
			UPDATE quota_deliveries SET status='unknown', next_attempt_at=NULL WHERE status='sending'
			RETURNING id,episode_id,attempts
		), history AS (
			UPDATE quota_delivery_attempts a SET status='unknown',finished_at=$1,
				reason='送信処理が中断されたため Discord への到達を確認できません'
			FROM recovered r WHERE a.delivery_id=r.id AND a.attempt=r.attempts
		)
		UPDATE quota_episodes e SET last_terminal_at=$1,
			next_reminder_at=$1::timestamptz+make_interval(hours=>(SELECT reminder_hours FROM quota_settings))
		FROM recovered r WHERE e.id=r.episode_id AND e.closed_at IS NULL`, now)
		return err
	})
}

// Claim persists the attempt before the HTTP request leaves the process.
func (s *Store) Claim(ctx context.Context, db DB, now time.Time) (*domain.Delivery, error) {
	var delivery *domain.Delivery
	err := transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		settings, err := s.settings(ctx, tx)
		if err != nil {
			return err
		}
		if !settings.Enabled || !settings.WebhookConfigured ||
			settings.WebhookError != "" || settings.WebhookPauseUntil != nil && now.Before(*settings.WebhookPauseUntil) {
			return nil
		}
		c, err := s.collection(ctx, tx, now)
		if err != nil || !c.Usable(now, s.StaleAfter) {
			return err
		}
		var candidate domain.Delivery
		err = tx.QueryRow(ctx, `WITH due(episode_id,id,kind,pool_id,proxmox_user,exceeded,collected_at,due_at) AS (
			SELECT e.id,COALESCE(j.id,0),COALESCE(j.kind,'reminder'),p.id,p.proxmox_user,
				p.exceeded,p.collected_at,COALESCE(j.next_attempt_at,e.next_reminder_at)
			FROM quota_episodes e JOIN quota_pools p ON p.id=e.pool_id
			JOIN quota_observed_pools o ON o.id=p.id
			LEFT JOIN quota_deliveries j ON j.episode_id=e.id AND j.kind <> 'resolution'
				AND j.status IN ('queued','retry','sending')
			WHERE e.closed_at IS NULL
				AND ((j.status IN ('queued','retry') AND j.next_attempt_at<=$1)
					OR (j.id IS NULL AND e.next_reminder_at<=$1))
			UNION ALL
			SELECT e.id,j.id,j.kind,e.pool_id,j.resolution_owner,'[]'::jsonb,j.resolution_collected_at,j.next_attempt_at
			FROM quota_deliveries j JOIN quota_episodes e ON e.id=j.episode_id
			WHERE e.closed_at IS NOT NULL AND j.kind='resolution' AND j.status IN ('queued','retry') AND j.next_attempt_at<=$1
		)
		SELECT episode_id,id,kind,pool_id,proxmox_user,exceeded,collected_at FROM due ORDER BY due_at,episode_id LIMIT 1`, now).
			Scan(&candidate.EpisodeID, &candidate.ID, &candidate.Kind, &candidate.PoolID, &candidate.ProxmoxUser,
				&candidate.Exceeded, &candidate.CollectedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if candidate.ID == 0 {
			err = tx.QueryRow(ctx, `INSERT INTO quota_deliveries(episode_id,kind,status,attempts)
				VALUES ($1,'reminder','sending',1) RETURNING id,attempts`, candidate.EpisodeID).Scan(&candidate.ID, &candidate.Attempt)
		} else {
			err = tx.QueryRow(ctx, `UPDATE quota_deliveries SET status='sending',next_attempt_at=NULL,attempts=attempts+1
				WHERE id=$1 RETURNING attempts`, candidate.ID).Scan(&candidate.Attempt)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO quota_delivery_attempts(delivery_id,attempt,pool_id,proxmox_user,
			started_at,status,collected_at,exceeded) VALUES ($1,$2,$3,$4,$5,'sending',$6,$7)`,
			candidate.ID, candidate.Attempt, candidate.PoolID, candidate.ProxmoxUser, now, candidate.CollectedAt, candidate.Exceeded); err != nil {
			return err
		}
		delivery = &candidate
		return nil
	})
	return delivery, err
}

func (s *Store) Finish(ctx context.Context, db DB, d domain.Delivery, at time.Time, result domain.SendResult) error {
	return transaction(ctx, db, stateLock, func(tx pgx.Tx) error {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT closed_at IS NULL FROM quota_episodes WHERE id=$1`, d.EpisodeID).Scan(&active); err != nil {
			return err
		}
		status := result.Status
		var retryAt *time.Time
		if status == "retry" || status == "blocked" {
			status = "canceled"
			if active || d.Kind == "resolution" {
				status = "retry"
				due := at.Add(max(domain.RetryDelay(d.Attempt), result.RetryAfter))
				retryAt = &due
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE quota_deliveries SET status=$2,next_attempt_at=$3
			WHERE id=$1 AND status='sending' AND attempts=$4`, d.ID, status, retryAt, d.Attempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("notification attempt is no longer owned")
		}
		if _, err := tx.Exec(ctx, `UPDATE quota_delivery_attempts SET status=$3,finished_at=$4,retry_at=$5,reason=$6,message_id=$7
			WHERE delivery_id=$1 AND attempt=$2`, d.ID, d.Attempt, result.Status, at, retryAt, result.Reason, result.MessageID); err != nil {
			return err
		}
		if result.WebhookPause > 0 || result.Status == "blocked" {
			blockedReason := ""
			var pause *time.Time
			if result.Status == "blocked" {
				blockedReason = result.Reason
			} else {
				until := at.Add(result.WebhookPause)
				pause = &until
			}
			if _, err := tx.Exec(ctx, `UPDATE quota_settings SET webhook_key=$1,webhook_pause_until=$2,webhook_error=$3`,
				s.WebhookKey, pause, blockedReason); err != nil {
				return err
			}
		}
		if active && status != "retry" {
			_, err = tx.Exec(ctx, `UPDATE quota_episodes SET last_terminal_at=$2,
				next_reminder_at=$2::timestamptz+make_interval(hours=>(SELECT reminder_hours FROM quota_settings)) WHERE id=$1`, d.EpisodeID, at)
		}
		return err
	})
}
