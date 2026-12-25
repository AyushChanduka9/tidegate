package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"tidegate/internal/keydef"
	"tidegate/internal/risk"
	"tidegate/internal/rollout"
)

// Rollout is a consistent snapshot of one rollout and everything that decides
// its next step.
type Rollout struct {
	rollout.Rollout
	KeyID           int64
	Def             *keydef.Definition
	FromVersion     int64
	ToVersion       int64
	FromDigest      string
	ToDigest        string
	Profile         string
	Risk            json.RawMessage
	PublishedBy     string
	EmergencyReason string
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	Now             time.Time // database clock when this was read

	Targets []rollout.Target
	Reasons map[string]string // per instance, why it reverted
	Joiners []rollout.Target
}

const rolloutSelect = `
	SELECT r.id, r.state, r.state_version, r.waves, r.current_wave, r.wave_phase, r.phase_started, r.bake_ms,
	       r.extended, r.fail_streak, r.reason, r.key_id, k.definition, r.from_version, r.to_version, f.digest, t.digest,
	       r.profile, r.risk, r.published_by, r.emergency_reason, r.created_at, r.started_at, r.finished_at, now()
	FROM rollouts r JOIN config_keys k ON k.id = r.key_id
	JOIN versions f ON f.id = r.from_version JOIN versions t ON t.id = r.to_version `

func scanRollout(row pgx.CollectableRow) (*Rollout, error) {
	var r Rollout
	var def []byte
	var bakeMS int64
	err := row.Scan(&r.ID, &r.State, &r.StateVersion, &r.Waves, &r.CurrentWave, &r.Phase, &r.PhaseStarted, &bakeMS,
		&r.Extended, &r.FailStreak, &r.Reason, &r.KeyID, &def, &r.FromVersion, &r.ToVersion, &r.FromDigest, &r.ToDigest,
		&r.Profile, &r.Risk, &r.PublishedBy, &r.EmergencyReason, &r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.Now)
	if err != nil {
		return nil, err
	}
	r.Bake = time.Duration(bakeMS) * time.Millisecond
	r.Def, err = keydef.FromJSON(def)
	if err == nil {
		r.Machine = r.Def.Source == keydef.SourceMachine
	}
	return &r, err
}

// Work lists rollouts the engine should look at: active ones, and waiting ones
// whose key is free.
func (s *Store) Work(ctx context.Context) (active, startable []int64, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.state = 'PENDING' FROM rollouts r JOIN config_keys k ON k.id = r.key_id
		WHERE r.state IN ('VALIDATING','RUNNING','PAUSED','ROLLING_BACK')
		   OR (r.state = 'PENDING' AND k.frozen_reason IS NULL AND NOT EXISTS (
		       SELECT 1 FROM rollouts a WHERE a.key_id = r.key_id
		       AND a.state IN ('VALIDATING','AWAITING_APPROVAL','RUNNING','PAUSED','ROLLING_BACK')))
		ORDER BY r.id`)
	if err != nil {
		return nil, nil, err
	}
	var id int64
	var pending bool
	_, err = pgx.ForEachRow(rows, []any{&id, &pending}, func() error {
		if pending {
			startable = append(startable, id)
		} else {
			active = append(active, id)
		}
		return nil
	})
	return active, startable, err
}

// BeginValidation moves a waiting rollout to VALIDATING. Its starting point is
// refreshed: the stable version may have moved while it waited.
func (s *Store) BeginValidation(ctx context.Context, id int64) error {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var keyID, stable, to int64
		err := tx.QueryRow(ctx, `SELECT k.id, k.stable_version, r.to_version FROM config_keys k JOIN rollouts r ON r.key_id = k.id
			WHERE r.id = $1 AND r.state = 'PENDING' AND k.frozen_reason IS NULL FOR UPDATE OF k`, id).Scan(&keyID, &stable, &to)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		} else if err != nil {
			return err
		}
		if stable == to {
			return supersedePending(ctx, tx, keyID, "already stable")
		}
		tag, err := tx.Exec(ctx, `UPDATE rollouts SET state = 'VALIDATING', state_version = state_version + 1,
			from_version = $2, phase_started = now() WHERE id = $1 AND state = 'PENDING'`, id, stable)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStale
		}
		return notifyWork(ctx, tx)
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "one_active_rollout" {
		return ErrStale // another rollout of this key got there first
	}
	return err
}

func (s *Store) LoadRollout(ctx context.Context, id int64) (*Rollout, error) {
	var out *Rollout
	// Repeatable read, so the rollout and its targets belong to one moment.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, rolloutSelect+`WHERE r.id = $1`, id)
		r, err := pgx.CollectExactlyOneRow(rows, scanRollout)
		if err != nil {
			return notFound(err)
		}
		r.Reasons = map[string]string{}
		rows, _ = tx.Query(ctx, `SELECT t.instance_id, t.stratum, t.wave, t.status, i.last_seen_at, t.reason
			FROM rollout_targets t JOIN instances i ON i.id = t.instance_id WHERE t.rollout_id = $1 ORDER BY t.wave, t.instance_id`, id)
		var t rollout.Target
		var reason string
		if _, err := pgx.ForEachRow(rows, []any{&t.InstanceID, &t.Stratum, &t.Wave, &t.Status, &t.LastSeen, &reason}, func() error {
			r.Targets = append(r.Targets, t)
			if reason != "" {
				r.Reasons[t.InstanceID] = reason
			}
			return nil
		}); err != nil {
			return err
		}
		if r.State == rollout.Running && r.CurrentWave == r.Waves-1 {
			if r.Joiners, err = liveInstances(ctx, tx, r.KeyID, id, r.Def); err != nil {
				return err
			}
		}
		out = r
		return nil
	})
	return out, err
}

// Candidates are the live instances that would receive the key now.
func (s *Store) Candidates(ctx context.Context, r *Rollout) ([]rollout.Target, error) {
	var out []rollout.Target
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		out, err = liveInstances(ctx, tx, r.KeyID, r.ID, r.Def)
		return err
	})
	return out, err
}

func liveInstances(ctx context.Context, tx pgx.Tx, keyID, rolloutID int64, def *keydef.Definition) ([]rollout.Target, error) {
	rows, _ := tx.Query(ctx, `
		SELECT i.id, i.labels, i.last_seen_at FROM instances i JOIN config_keys k ON k.id = $1
		WHERE i.env = k.env AND i.labels @> k.selector AND i.last_seen_at > now() - interval '`+liveWindow+`'
		  AND NOT EXISTS (SELECT 1 FROM rollout_targets t WHERE t.rollout_id = $2 AND t.instance_id = i.id)
		ORDER BY i.id`, keyID, rolloutID)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rollout.Target, error) {
		t := rollout.Target{Status: rollout.Waiting}
		var labels map[string]string
		err := row.Scan(&t.InstanceID, &labels, &t.LastSeen)
		t.Stratum = def.Stratum(labels)
		return t, err
	})
}

func (s *Store) ListRollouts(ctx context.Context, env, key string, limit int) ([]*Rollout, error) {
	rows, _ := s.pool.Query(ctx, rolloutSelect+`WHERE ($1 = '' OR k.env = $1) AND ($2 = '' OR k.key = $2)
		ORDER BY r.id DESC LIMIT $3`, env, key, limit)
	return pgx.CollectRows(rows, scanRollout)
}

// Transition is a decision plus what validation found out.
type Transition struct {
	rollout.Decision
	Plan       []rollout.Target // new targets, inserted as WAITING
	Risk       *risk.Assessment
	Profile    string
	ChangeSize int
	Actor      string
	Data       map[string]any // stored with the event, so people can see why
}

// Apply writes one transition, or returns ErrStale and writes nothing.
func (s *Store) Apply(ctx context.Context, r *Rollout, t Transition) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		n := t.Next
		var riskJSON []byte
		if t.Risk != nil {
			riskJSON, _ = json.Marshal(t.Risk)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE rollouts SET state = $3, state_version = state_version + 1, waves = $4, current_wave = $5, wave_phase = $6,
				phase_started = $7, bake_ms = $8, extended = $9, fail_streak = $10, reason = $11,
				risk = coalesce($12, risk), profile = coalesce(nullif($13, ''), profile), change_size = greatest(change_size, $14),
				started_at = CASE WHEN started_at IS NULL AND $3 = 'RUNNING' THEN now() ELSE started_at END,
				finished_at = CASE WHEN $15 THEN now() END
			WHERE id = $1 AND state_version = $2`,
			r.ID, r.StateVersion, n.State, n.Waves, n.CurrentWave, n.Phase, n.PhaseStarted, n.Bake.Milliseconds(),
			n.Extended, n.FailStreak, n.Reason, riskJSON, t.Profile, t.ChangeSize, n.State.Terminal())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStale
		}
		if err := insertTargets(ctx, tx, r.ID, append(t.Plan, t.AddTargets...)); err != nil {
			return err
		}
		if err := applyTargets(ctx, tx, r, t.Decision); err != nil {
			return err
		}
		if err := applyKey(ctx, tx, r, t.Decision); err != nil {
			return err
		}
		data := map[string]any{"wave": n.CurrentWave, "waves": n.Waves}
		if n.Reason != "" {
			data["reason"] = n.Reason
		}
		if len(t.MarkLost) > 0 {
			data["lost"] = t.MarkLost
		}
		for k, v := range t.Data {
			data[k] = v
		}
		if err := addEvent(ctx, tx, r.KeyID, r.ID, t.Actor, t.Kind, data); err != nil {
			return err
		}
		if len(t.Release)+len(t.Restore) > 0 || t.SetStable {
			if err := notifyKey(ctx, tx, r.KeyID); err != nil {
				return err
			}
		}
		return notifyWork(ctx, tx)
	})
}

func insertTargets(ctx context.Context, tx pgx.Tx, rolloutID int64, ts []rollout.Target) error {
	if len(ts) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"rollout_targets"}, []string{"rollout_id", "instance_id", "stratum", "wave", "status"},
		pgx.CopyFromSlice(len(ts), func(i int) ([]any, error) {
			return []any{rolloutID, ts[i].InstanceID, ts[i].Stratum, ts[i].Wave, string(rollout.Waiting)}, nil
		}))
	return err
}

func applyTargets(ctx context.Context, tx pgx.Tx, r *Rollout, d rollout.Decision) error {
	if len(d.Release) > 0 {
		tag, err := tx.Exec(ctx, `UPDATE rollout_targets SET status = 'ASSIGNED'
			WHERE rollout_id = $1 AND instance_id = ANY($2) AND status = 'WAITING'`, r.ID, d.Release)
		if err != nil {
			return err
		}
		if int(tag.RowsAffected()) != len(d.Release) {
			return fmt.Errorf("released %d targets, expected %d", tag.RowsAffected(), len(d.Release))
		}
		if err := assign(ctx, tx, r.KeyID, d.Release, r.ToVersion, r.ID); err != nil {
			return err
		}
	}
	if len(d.MarkLost) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE rollout_targets SET status = 'LOST'
			WHERE rollout_id = $1 AND instance_id = ANY($2) AND status IN ('ASSIGNED','APPLIED')`, r.ID, d.MarkLost); err != nil {
			return err
		}
	}
	if len(d.Restore) > 0 {
		return assign(ctx, tx, r.KeyID, d.Restore, r.FromVersion, r.ID)
	}
	return nil
}

func applyKey(ctx context.Context, tx pgx.Tx, r *Rollout, d rollout.Decision) error {
	if d.Quarantine {
		if _, err := tx.Exec(ctx, `UPDATE versions SET quarantined = true WHERE id = $1`, r.ToVersion); err != nil {
			return err
		}
	}
	if d.Outcome != rollout.NoOutcome {
		var history string
		if err := tx.QueryRow(ctx, `SELECT outcomes FROM config_keys WHERE id = $1 FOR UPDATE`, r.KeyID).Scan(&history); err != nil {
			return err
		}
		history, trip := rollout.RecordOutcome(history, d.Outcome)
		if _, err := tx.Exec(ctx, `UPDATE config_keys SET outcomes = $2 WHERE id = $1`, r.KeyID, history); err != nil {
			return err
		}
		if trip && r.Machine {
			reason := "too many bad versions (" + history + ")"
			if _, err := tx.Exec(ctx, `UPDATE config_keys SET frozen_reason = $2 WHERE id = $1`, r.KeyID, reason); err != nil {
				return err
			}
			if err := supersedePending(ctx, tx, r.KeyID, "key frozen"); err != nil {
				return err
			}
			if err := addEvent(ctx, tx, r.KeyID, r.ID, "breaker", "key_frozen", map[string]any{"reason": reason}); err != nil {
				return err
			}
		}
	}
	if d.SetStable {
		if _, err := tx.Exec(ctx, `UPDATE config_keys SET stable_version = $2 WHERE id = $1`, r.KeyID, r.ToVersion); err != nil {
			return err
		}
		if err := assignMissing(ctx, tx, r.KeyID, ""); err != nil {
			return err
		}
		// Everyone who was not part of the rollout converges now.
		if _, err := tx.Exec(ctx, `UPDATE assignments SET version_id = $2, generation = generation + 1, rollout_id = 0
			WHERE key_id = $1 AND version_id <> $2`, r.KeyID, r.ToVersion); err != nil {
			return err
		}
	}
	return nil
}

// ChangeHistory feeds the risk score.
type ChangeHistory struct {
	PastSizes        []int
	RecentRollbacks  int
	DaysSinceChanged float64 // -1 when the key never changed
	FleetShare       float64
}

func (s *Store) ChangeHistory(ctx context.Context, r *Rollout) (ChangeHistory, error) {
	h := ChangeHistory{DaysSinceChanged: -1}
	rows, _ := s.pool.Query(ctx, `SELECT change_size FROM rollouts WHERE key_id = $1 AND state = 'COMPLETED' ORDER BY id DESC LIMIT 100`, r.KeyID)
	var err error
	if h.PastSizes, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return h, err
	}
	var days *float64
	err = s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM rollouts WHERE key_id = $1 AND state = 'ROLLED_BACK' AND finished_at > now() - interval '30 days'),
		       (SELECT extract(epoch FROM now() - max(finished_at))::float8 / 86400 FROM rollouts WHERE key_id = $1 AND state = 'COMPLETED'),
		       (SELECT coalesce(avg((i.labels @> k.selector)::int), 0)::float8 FROM instances i JOIN config_keys k ON k.id = $1 WHERE i.env = k.env)`,
		r.KeyID).Scan(&h.RecentRollbacks, &days, &h.FleetShare)
	if days != nil {
		h.DaysSinceChanged = *days
	}
	return h, err
}

// AddEvaluation stores the judge's numbers, so people can see why a rollout
// stopped and charts can be drawn without asking Prometheus again.
func (s *Store) AddEvaluation(ctx context.Context, r *Rollout, actor string, v rollout.Verdict, checks any) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		return addEvent(ctx, tx, r.KeyID, r.ID, actor, "evaluated", map[string]any{
			"wave": r.CurrentWave, "phase": r.Phase, "verdict": v.Result, "reason": v.Reason, "checks": checks})
	})
}

func (s *Store) RecentIncidents(ctx context.Context, keyID int64) ([]string, error) {
	rows, _ := s.pool.Query(ctx, `SELECT reason FROM rollouts WHERE key_id = $1 AND state = 'ROLLED_BACK'
		AND finished_at > now() - interval '30 days' ORDER BY id DESC LIMIT 5`, keyID)
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
