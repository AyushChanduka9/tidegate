package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"tidegate/internal/rollout"
)

// RegisterInstance stores a connecting agent and makes sure it has an
// assignment for every key it matches.
func (s *Store) RegisterInstance(ctx context.Context, env, id string, labels map[string]string) error {
	if labels == nil {
		labels = map[string]string{}
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Without the WHERE, a staging certificate for the same name could take
		// over a production server's place.
		tag, err := tx.Exec(ctx, `
			INSERT INTO instances (id, env, labels, last_seen_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (id) DO UPDATE SET labels = excluded.labels, last_seen_at = now()
			WHERE instances.env = excluded.env`, id, env, labels)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: instance %s belongs to another environment", ErrConflict, id)
		}
		// The share lock orders this against a rollout that is completing.
		rows, _ := tx.Query(ctx, `SELECT k.id FROM config_keys k WHERE k.env = $1 AND $2::jsonb @> k.selector
			AND NOT EXISTS (SELECT 1 FROM assignments a WHERE a.key_id = k.id AND a.instance_id = $3)
			ORDER BY k.id FOR SHARE OF k`, env, labels, id)
		keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := assignMissing(ctx, tx, k, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Touch records heartbeats for many instances in one statement.
func (s *Store) Touch(ctx context.Context, ids []string) error {
	_, err := s.pool.Exec(ctx, `UPDATE instances SET last_seen_at = now() WHERE id = ANY($1)`, ids)
	return err
}

// Desired is what one instance should run for one key.
type Desired struct {
	InstanceID   string
	KeyID        int64
	Key          string
	Digest       string
	Signature    []byte
	Generation   int64
	RolloutID    int64
	StableDigest string
}

// DesiredFor reads assignments of the given instances; keyID 0 means all keys.
func (s *Store) DesiredFor(ctx context.Context, ids []string, keyID int64) ([]Desired, error) {
	rows, _ := s.pool.Query(ctx, `
		SELECT a.instance_id, k.id, k.key, v.digest, v.signature, a.generation, a.rollout_id, coalesce(sv.digest, '')
		FROM assignments a
		JOIN config_keys k ON k.id = a.key_id
		JOIN versions v ON v.id = a.version_id
		LEFT JOIN versions sv ON sv.id = k.stable_version
		WHERE a.instance_id = ANY($1) AND ($2 = 0 OR a.key_id = $2)`, ids, keyID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Desired])
}

type Report struct {
	Env, InstanceID, Key, Digest string
	Generation                   int64
	Reverted                     bool // also set when the agent rejected the content
	Reason                       string
}

// RecordReport updates one target from an agent's report. Reports can arrive
// late, twice or for a rollout that is over, so every update names the statuses
// it may replace.
func (s *Store) RecordReport(ctx context.Context, r Report) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var keyID, rolloutID, from int64
		var isTo, isFrom bool
		var state rollout.State
		err := tx.QueryRow(ctx, `
			SELECT k.id, r.id, r.from_version, r.state, r.to_version = v.id, r.from_version = v.id
			FROM config_keys k
			JOIN versions v ON v.key_id = k.id AND v.digest = $3
			JOIN rollouts r ON r.key_id = k.id AND r.state IN ('RUNNING','PAUSED','ROLLING_BACK')
			WHERE k.env = $1 AND k.key = $2`, r.Env, r.Key, r.Digest).Scan(&keyID, &rolloutID, &from, &state, &isTo, &isFrom)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no rollout is interested
		} else if err != nil {
			return err
		}
		switch {
		case isTo && r.Reverted && state != rollout.RollingBack:
			tag, err := tx.Exec(ctx, `UPDATE rollout_targets SET status = 'REVERTED', reason = $3
				WHERE rollout_id = $1 AND instance_id = $2 AND status IN ('ASSIGNED','APPLIED','LOST')`, rolloutID, r.InstanceID, r.Reason)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			// Stop assigning the version to a server that refused it.
			if err := assign(ctx, tx, keyID, []string{r.InstanceID}, from, rolloutID); err != nil {
				return err
			}
			if err := addEvent(ctx, tx, keyID, rolloutID, r.InstanceID, "instance_reverted", map[string]any{"reason": r.Reason}); err != nil {
				return err
			}
			if err := notifyKey(ctx, tx, keyID); err != nil {
				return err
			}
		case isTo && !r.Reverted && state != rollout.RollingBack:
			tag, err := tx.Exec(ctx, `UPDATE rollout_targets SET status = 'APPLIED'
				WHERE rollout_id = $1 AND instance_id = $2 AND status IN ('ASSIGNED','LOST')`, rolloutID, r.InstanceID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
		case isFrom && state == rollout.RollingBack:
			// Only a report about the rollback assignment itself counts, not
			// an old one from before the new version arrived.
			tag, err := tx.Exec(ctx, `UPDATE rollout_targets t SET status = 'ROLLED_BACK'
				FROM assignments a
				WHERE t.rollout_id = $1 AND t.instance_id = $2 AND t.status IN ('ASSIGNED','APPLIED','LOST')
				  AND a.instance_id = t.instance_id AND a.key_id = $3 AND a.generation = $4`,
				rolloutID, r.InstanceID, keyID, r.Generation)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
		default:
			return nil
		}
		return notifyWork(ctx, tx)
	})
}

func assign(ctx context.Context, tx pgx.Tx, keyID int64, ids []string, versionID, rolloutID int64) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO assignments (instance_id, key_id, version_id, generation, rollout_id)
		SELECT id, $2, $3, 1, $4 FROM unnest($1::text[]) AS id ORDER BY id
		ON CONFLICT (instance_id, key_id) DO UPDATE SET version_id = excluded.version_id,
			generation = assignments.generation + 1, rollout_id = excluded.rollout_id`, ids, keyID, versionID, rolloutID)
	return err
}

type InstanceView struct {
	ID             string
	Labels         map[string]string
	Online         bool
	LastSeen       time.Time
	AssignedDigest string
	TargetStatus   string
	Wave           int
}

// ListInstances shows the fleet as seen by one key, or without assignments when
// keyID is 0.
func (s *Store) ListInstances(ctx context.Context, env string, keyID, rolloutID int64) ([]InstanceView, error) {
	rows, _ := s.pool.Query(ctx, `
		SELECT i.id, i.labels, i.last_seen_at > now() - interval '15 seconds', i.last_seen_at,
		       coalesce(v.digest, ''), coalesce(t.status, ''), coalesce(t.wave, 0)
		FROM instances i
		LEFT JOIN assignments a ON a.instance_id = i.id AND a.key_id = $2
		LEFT JOIN versions v ON v.id = a.version_id
		LEFT JOIN rollout_targets t ON t.instance_id = i.id AND t.rollout_id = $3
		WHERE ($1 = '' OR i.env = $1) AND i.last_seen_at > now() - interval '10 minutes'
		  AND ($2 = 0 OR a.key_id IS NOT NULL)
		ORDER BY i.id`, env, keyID, rolloutID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[InstanceView])
}
