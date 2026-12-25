// Package store is the only code that talks to Postgres, the single source of
// truth. Every state change is one transaction guarded by state_version.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tidegate/internal/keydef"
	"tidegate/migrations"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrStale means another replica changed the rollout first. The caller
	// reads again; nothing was written.
	ErrStale = errors.New("rollout changed since it was read")
	// ErrConflict is a request that does not fit the current state.
	ErrConflict = errors.New("conflict")
)

const (
	Channel = "tidegate"
	// liveWindow: instances silent for longer are not picked as targets.
	liveWindow = "30 seconds"
)

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &Store{pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies missing migrations. The advisory lock lets several replicas
// start at the same time.
func (s *Store) Migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7416200)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY)`); err != nil {
			return err
		}
		files, err := fs.Glob(migrations.FS, "*.sql")
		if err != nil {
			return err
		}
		for _, name := range files { // Glob returns sorted names
			tag, err := tx.Exec(ctx, `INSERT INTO schema_migrations VALUES ($1) ON CONFLICT DO NOTHING`, name)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			sql, err := migrations.FS.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}
		}
		return nil
	})
}

func (s *Store) tx(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, f)
}

// --- notifications ---

// Notice tells other replicas that something changed. It is only a hint: a
// lost notice is covered by periodic resyncs.
type Notice struct {
	KeyID int64 // assignments of this key changed; 0 means rollout work or events
}

func notifyKey(ctx context.Context, tx pgx.Tx, keyID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, "key:"+strconv.FormatInt(keyID, 10))
	return err
}

func notifyWork(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1, 'work')`, Channel)
	return err
}

// Listen calls f for every notice until ctx ends or the connection breaks.
func (s *Store) Listen(ctx context.Context, f func(Notice)) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The session is dropped, not returned: it still has LISTEN active.
	raw := conn.Hijack()
	defer raw.Close(context.WithoutCancel(ctx))
	if _, err := raw.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	for {
		n, err := raw.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var notice Notice
		if id, ok := strings.CutPrefix(n.Payload, "key:"); ok {
			notice.KeyID, _ = strconv.ParseInt(id, 10, 64)
		}
		f(notice)
	}
}

// --- lease ---

// AcquireLease takes or renews a lease. The lease only avoids duplicate work;
// correctness comes from state_version. The database clock decides, so replica
// clocks do not matter.
func (s *Store) AcquireLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO leases (name, holder, expires_at) VALUES ($1, $2, now() + $3::interval)
		ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, expires_at = excluded.expires_at
		WHERE leases.holder = excluded.holder OR leases.expires_at < now()`,
		name, holder, ttl)
	return tag.RowsAffected() == 1, err
}

func (s *Store) ReleaseLease(ctx context.Context, name, holder string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM leases WHERE name = $1 AND holder = $2`, name, holder)
	return err
}

func (s *Store) LeaseHolder(ctx context.Context, name string) (string, error) {
	var h string
	err := s.pool.QueryRow(ctx, `SELECT holder FROM leases WHERE name = $1 AND expires_at > now()`, name).Scan(&h)
	return h, notFound(err)
}

// --- tokens ---

type Role string

const (
	Viewer    Role = "viewer"
	Publisher Role = "publisher"
	Approver  Role = "approver"
)

func (s *Store) PutToken(ctx context.Context, name string, role Role, hash []byte) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO api_tokens (token_hash, name, role) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET token_hash = excluded.token_hash, role = excluded.role`, hash, name, role)
	return err
}

func (s *Store) LookupToken(ctx context.Context, hash []byte) (name string, role Role, err error) {
	err = s.pool.QueryRow(ctx, `SELECT name, role FROM api_tokens WHERE token_hash = $1`, hash).Scan(&name, &role)
	return name, role, notFound(err)
}

// --- keys and versions ---

type Key struct {
	ID            int64
	Def           *keydef.Definition
	StableVersion int64 // 0 when none
	StableDigest  string
	FrozenReason  string
	Outcomes      string
	ActiveRollout int64
}

const keySelect = `
	SELECT k.id, k.definition, coalesce(k.stable_version, 0), coalesce(v.digest, ''),
	       coalesce(k.frozen_reason, ''), k.outcomes,
	       coalesce((SELECT r.id FROM rollouts r WHERE r.key_id = k.id
	                 AND r.state IN ('VALIDATING','AWAITING_APPROVAL','RUNNING','PAUSED','ROLLING_BACK')), 0)
	FROM config_keys k LEFT JOIN versions v ON v.id = k.stable_version `

func scanKey(row pgx.CollectableRow) (Key, error) {
	var k Key
	var def []byte
	if err := row.Scan(&k.ID, &def, &k.StableVersion, &k.StableDigest, &k.FrozenReason, &k.Outcomes, &k.ActiveRollout); err != nil {
		return k, err
	}
	var err error
	k.Def, err = keydef.FromJSON(def)
	return k, err
}

func (s *Store) GetKey(ctx context.Context, env, key string) (Key, error) {
	rows, _ := s.pool.Query(ctx, keySelect+`WHERE k.env = $1 AND k.key = $2`, env, key)
	k, err := pgx.CollectExactlyOneRow(rows, scanKey)
	return k, notFound(err)
}

func (s *Store) ListKeys(ctx context.Context, env string) ([]Key, error) {
	rows, _ := s.pool.Query(ctx, keySelect+`WHERE $1 = '' OR k.env = $1 ORDER BY k.env, k.key`, env)
	return pgx.CollectRows(rows, scanKey)
}

func (s *Store) PutKey(ctx context.Context, def *keydef.Definition, actor string) error {
	data, err := json.Marshal(def)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `
			INSERT INTO config_keys (env, key, definition, selector) VALUES ($1, $2, $3, $4)
			ON CONFLICT (env, key) DO UPDATE SET definition = excluded.definition, selector = excluded.selector
			RETURNING id`, def.Env, def.Key, data, def.Selector).Scan(&id)
		if err != nil {
			return err
		}
		if err := assignMissing(ctx, tx, id, ""); err != nil {
			return err
		}
		if err := addEvent(ctx, tx, id, 0, actor, "key_applied", json.RawMessage(data)); err != nil {
			return err
		}
		return notifyKey(ctx, tx, id)
	})
}

// assignMissing gives matching instances without an assignment the stable
// version. The caller must hold a lock on the key row, so that this cannot
// interleave with a completing rollout that moves the stable pointer.
func assignMissing(ctx context.Context, tx pgx.Tx, keyID int64, instanceID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO assignments (instance_id, key_id, version_id, generation)
		SELECT i.id, k.id, k.stable_version, 1
		FROM config_keys k JOIN instances i ON i.env = k.env AND i.labels @> k.selector
		WHERE k.id = $1 AND k.stable_version IS NOT NULL AND ($2 = '' OR i.id = $2)
		ON CONFLICT DO NOTHING`, keyID, instanceID)
	return err
}

type Version struct {
	ID          int64
	Digest      string
	SizeBytes   int64
	PublishedBy string
	Quarantined bool
	CreatedAt   time.Time
}

func (s *Store) ListVersions(ctx context.Context, keyID int64, limit int) ([]Version, error) {
	rows, _ := s.pool.Query(ctx, `SELECT id, digest, size_bytes, published_by, quarantined, created_at
		FROM versions WHERE key_id = $1 ORDER BY id DESC LIMIT $2`, keyID, limit)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Version])
}

func (s *Store) HasVersion(ctx context.Context, env, key, digest string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM versions v JOIN config_keys k ON k.id = v.key_id
		WHERE k.env = $1 AND k.key = $2 AND v.digest = $3)`, env, key, digest).Scan(&ok)
	return ok, err
}

// MayRead reports whether an instance receives a key and the digest is one of
// that key's versions.
func (s *Store) MayRead(ctx context.Context, env, instance, key, digest string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM versions v
		JOIN config_keys k ON k.id = v.key_id
		JOIN assignments a ON a.key_id = k.id
		JOIN instances i ON i.id = a.instance_id AND i.env = k.env AND i.labels @> k.selector
		WHERE k.env = $1 AND i.id = $2 AND k.key = $3 AND v.digest = $4)`, env, instance, key, digest).Scan(&ok)
	return ok, err
}

type PublishOutcome int

const (
	Queued PublishOutcome = iota
	Unchanged
	KeyFrozen
	Quarantined
	NeedsFirstVersion
)

type NewVersion struct {
	Env, Key, Digest string
	Size             int64
	Signature        []byte
	By               string
	EmergencyReason  string
}

// Publish records a version and queues a rollout for it. Only the newest
// waiting version is kept: cancelling and restarting the running rollout
// instead would mean that a file rebuilt every few minutes never completes.
func (s *Store) Publish(ctx context.Context, v NewVersion) (outcome PublishOutcome, rolloutID int64, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var keyID, stable int64
		var frozen bool
		err := tx.QueryRow(ctx, `SELECT id, coalesce(stable_version, 0), frozen_reason IS NOT NULL
			FROM config_keys WHERE env = $1 AND key = $2 FOR UPDATE`, v.Env, v.Key).Scan(&keyID, &stable, &frozen)
		if err != nil {
			return notFound(err)
		}
		var versionID int64
		var quarantined bool
		// The no-op update makes RETURNING work for an existing digest too.
		err = tx.QueryRow(ctx, `
			INSERT INTO versions (key_id, digest, size_bytes, signature, published_by) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (key_id, digest) DO UPDATE SET digest = excluded.digest
			RETURNING id, quarantined`, keyID, v.Digest, v.Size, v.Signature, v.By).Scan(&versionID, &quarantined)
		if err != nil {
			return err
		}
		switch {
		case stable == 0:
			outcome = NeedsFirstVersion
		case versionID == stable:
			outcome = Unchanged
		case quarantined:
			outcome = Quarantined
		case frozen:
			outcome = KeyFrozen
		default:
			outcome = Queued
		}
		if outcome != Queued {
			return addEvent(ctx, tx, keyID, 0, v.By, "published", map[string]any{"digest": v.Digest, "outcome": outcome.String()})
		}
		err = tx.QueryRow(ctx, `SELECT id FROM rollouts WHERE key_id = $1 AND to_version = $2
			AND state IN ('PENDING','VALIDATING','AWAITING_APPROVAL','RUNNING','PAUSED')`, keyID, versionID).Scan(&rolloutID)
		if err == nil {
			outcome = Unchanged // this very version is already on its way
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := supersedePending(ctx, tx, keyID, "a newer version was published"); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO rollouts (key_id, from_version, to_version, state, published_by, emergency_reason)
			VALUES ($1, $2, $3, 'PENDING', $4, $5) RETURNING id`, keyID, stable, versionID, v.By, v.EmergencyReason).Scan(&rolloutID)
		if err != nil {
			return err
		}
		if err := addEvent(ctx, tx, keyID, rolloutID, v.By, "published", map[string]any{"digest": v.Digest, "size": v.Size}); err != nil {
			return err
		}
		return notifyWork(ctx, tx)
	})
	return outcome, rolloutID, err
}

func (o PublishOutcome) String() string {
	return [...]string{"queued", "unchanged", "key frozen", "quarantined", "needs first version"}[o]
}

func supersedePending(ctx context.Context, tx pgx.Tx, keyID int64, reason string) error {
	_, err := tx.Exec(ctx, `UPDATE rollouts SET state = 'SUPERSEDED', state_version = state_version + 1,
		reason = $2, finished_at = now() WHERE key_id = $1 AND state = 'PENDING'`, keyID, reason)
	return err
}

// SetFirstVersion makes a published version stable on a key that has none.
func (s *Store) SetFirstVersion(ctx context.Context, env, key, digest, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var keyID int64
		err := tx.QueryRow(ctx, `
			UPDATE config_keys k SET stable_version = v.id FROM versions v
			WHERE k.env = $1 AND k.key = $2 AND v.key_id = k.id AND v.digest = $3 AND k.stable_version IS NULL
			RETURNING k.id`, env, key, digest).Scan(&keyID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: the key already has a stable version, or the digest was never published", ErrConflict)
		} else if err != nil {
			return err
		}
		if err := assignMissing(ctx, tx, keyID, ""); err != nil {
			return err
		}
		if err := addEvent(ctx, tx, keyID, 0, actor, "first_version_set", map[string]any{"digest": digest}); err != nil {
			return err
		}
		return notifyKey(ctx, tx, keyID)
	})
}

func (s *Store) Unfreeze(ctx context.Context, env, key, reason, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE config_keys SET frozen_reason = NULL, outcomes = ''
			WHERE env = $1 AND key = $2 AND frozen_reason IS NOT NULL RETURNING id`, env, key).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s/%s is not frozen", ErrConflict, env, key)
		} else if err != nil {
			return err
		}
		return addEvent(ctx, tx, id, 0, actor, "unfrozen", map[string]any{"reason": reason})
	})
}

func (s *Store) ReleaseQuarantine(ctx context.Context, env, key, digest, reason, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE versions v SET quarantined = false FROM config_keys k
			WHERE k.id = v.key_id AND k.env = $1 AND k.key = $2 AND v.digest = $3 AND v.quarantined RETURNING k.id`,
			env, key, digest).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: that version is not quarantined", ErrConflict)
		} else if err != nil {
			return err
		}
		return addEvent(ctx, tx, id, 0, actor, "quarantine_released", map[string]any{"digest": digest, "reason": reason})
	})
}

// --- events ---

type Event struct {
	ID        int64
	RolloutID int64
	Actor     string
	Kind      string
	Data      []byte
	CreatedAt time.Time
}

func addEvent(ctx context.Context, tx pgx.Tx, keyID, rolloutID int64, actor, kind string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO events (key_id, rollout_id, actor, kind, data) VALUES ($1, nullif($2, 0), $3, $4, $5)`,
		keyID, rolloutID, actor, kind, b)
	return err
}

func (s *Store) RolloutEvents(ctx context.Context, rolloutID int64) ([]Event, error) {
	rows, _ := s.pool.Query(ctx, `SELECT id, coalesce(rollout_id, 0), actor, kind, data, created_at
		FROM events WHERE rollout_id = $1 ORDER BY id`, rolloutID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}

// EventsAfter lists events newer than afterID; key may be empty for all keys.
func (s *Store) EventsAfter(ctx context.Context, env, key string, afterID int64) ([]Event, error) {
	rows, _ := s.pool.Query(ctx, `SELECT e.id, coalesce(e.rollout_id, 0), e.actor, e.kind, e.data, e.created_at
		FROM events e JOIN config_keys k ON k.id = e.key_id
		WHERE e.id > $1 AND ($2 = '' OR k.env = $2) AND ($3 = '' OR k.key = $3) ORDER BY e.id LIMIT 500`, afterID, env, key)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
