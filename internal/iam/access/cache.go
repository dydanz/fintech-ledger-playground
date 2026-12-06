// Package access keeps each logged-in user's effective access in Redis, as
// the set iam:access:<user_id> the guard checks (spec/2026-12-05 TRD - IAM
// §6.4). PostgreSQL is the source of truth: the set is built at login and
// rebuilt for the users with sessions whenever their access changes.
package access

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/session"
)

// KeyPrefix namespaces the sets: iam:access:<user_id>.
const KeyPrefix = "iam:access:"

// Empty is the only member of the set of a user with no access: Redis can't
// hold an empty set, and a missing key means "not built" (the guard treats
// both as no access).
const Empty = "-"

// lockClass is the first key of the per-user advisory lock
// pg_advisory_xact_lock(lockClass, hashtext(user_id)), which serialises
// every build of one user's set, so a login can't write a set read before
// a concurrent change committed.
const lockClass = 0x1A4D

type Cache struct {
	rdb redis.UniversalClient
}

func New(rdb redis.UniversalClient) *Cache { return &Cache{rdb: rdb} }

// KEYS[1] set, KEYS[2] the user's session index; ARGV[1] minimum TTL in ms,
// ARGV[2..] the members. The set lives as long as the user's newest session
// (the index's TTL), or the minimum if that's longer: at a first login the
// set is built before the session and its index exist. With neither, the
// user has no session and no set is kept.
var replaceScript = redis.NewScript(`
local ttl = redis.call('PTTL', KEYS[2])
local min = tonumber(ARGV[1])
if min > ttl then ttl = min end
redis.call('DEL', KEYS[1])
if ttl <= 0 then return 0 end
for i = 2, #ARGV do redis.call('SADD', KEYS[1], ARGV[i]) end
redis.call('PEXPIRE', KEYS[1], ttl)
return 1`)

// Replace makes userID's set exactly codes, atomically.
func (c *Cache) Replace(ctx context.Context, userID string, codes []string, minTTL time.Duration) error {
	if len(codes) == 0 {
		codes = []string{Empty}
	}
	args := make([]any, 0, len(codes)+1)
	args = append(args, minTTL.Milliseconds())
	for _, code := range codes {
		args = append(args, code)
	}
	if err := replaceScript.Run(ctx, c.rdb, []string{KeyPrefix + userID, session.UserIndexPrefix + userID}, args...).Err(); err != nil {
		return fmt.Errorf("redis replace access: %w", err)
	}
	return nil
}

// Drop deletes the sets of userIDs. Call it after ending all of a user's
// sessions, holding their lock (Lock): with no session the set is never
// rebuilt by Refresh, so it would keep access a later change takes away.
func (c *Cache) Drop(ctx context.Context, userIDs []string) error {
	if len(userIDs) == 0 {
		return nil
	}
	keys := make([]string, len(userIDs))
	for i, id := range userIDs {
		keys[i] = KeyPrefix + id
	}
	if err := c.rdb.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("redis drop access: %w", err)
	}
	return nil
}

// Active returns those of userIDs with a session (their session:user index
// exists), in the order given.
func (c *Cache) Active(ctx context.Context, userIDs []string) ([]string, error) {
	cmds := make([]*redis.IntCmd, len(userIDs))
	if _, err := c.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, id := range userIDs {
			cmds[i] = p.Exists(ctx, session.UserIndexPrefix+id)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("redis active users: %w", err)
	}
	var out []string
	for i, cmd := range cmds {
		if cmd.Val() == 1 {
			out = append(out, userIDs[i])
		}
	}
	return out, nil
}

// Build reads userID's effective access through q and replaces the set.
func (c *Cache) Build(ctx context.Context, q store.Querier, userID string, minTTL time.Duration) error {
	codes, err := store.EffectiveAccess(ctx, q, userID)
	if err != nil {
		return err
	}
	return c.Replace(ctx, userID, codes, minTTL)
}

// Refresh rebuilds the sets of those of userIDs who have a session, reading
// through tx, so a change made in tx is seen before it commits. It takes
// every user's advisory lock first (sorted, so two refreshes can't
// deadlock); the locks hold until tx ends, so a concurrent login waits for
// the change. It implements store.Refresher.
func (c *Cache) Refresh(ctx context.Context, tx pgx.Tx, userIDs []string) error {
	ids := sortedIDs(userIDs)
	if err := c.Lock(ctx, tx, ids); err != nil {
		return err
	}
	active, err := c.Active(ctx, ids)
	if err != nil {
		return err
	}
	for _, id := range active {
		if err := c.Build(ctx, tx, id, 0); err != nil {
			return err
		}
	}
	return nil
}

// Lock takes the advisory locks of userIDs in tx, in sorted order so two
// callers can't deadlock, in one round trip. They hold until tx ends.
// Refresh takes them too; the admin service takes them before a removal,
// so the change and the rebuild happen under them (TRD §6.4).
func (c *Cache) Lock(ctx context.Context, tx pgx.Tx, userIDs []string) error {
	ids := sortedIDs(userIDs)
	if len(ids) == 0 {
		return nil
	}
	// unnest keeps the array's order, so the locks are taken sorted.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext(id)) FROM unnest($2::text[]) AS id`, lockClass, ids); err != nil {
		return fmt.Errorf("lock access of %d users: %w", len(ids), err)
	}
	return nil
}

func sortedIDs(userIDs []string) []string {
	ids := slices.Clone(userIDs)
	slices.Sort(ids)
	return slices.Compact(ids)
}

// TxStarter is a pool.
type TxStarter interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// LoginBuilder builds a user's set at login (service.AccessBuilder).
type LoginBuilder struct {
	c  *Cache
	db TxStarter
}

func NewLoginBuilder(c *Cache, db TxStarter) *LoginBuilder { return &LoginBuilder{c: c, db: db} }

// BuildAtLogin builds userID's set under their advisory lock, to live at
// least ttl (the session's).
func (b *LoginBuilder) BuildAtLogin(ctx context.Context, userID string, ttl time.Duration) error {
	return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
		if err := b.c.Lock(ctx, tx, []string{userID}); err != nil {
			return err
		}
		return b.c.Build(ctx, tx, userID, ttl)
	})
}
