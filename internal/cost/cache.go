package cost

import (
	"container/list"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Cache keeps results of mart queries in the API process (measured in
// docs/runbooks/load-test.md). The mart changes only when the pipeline loads a period, and every
// load updates ct.source_partitions in the same transaction; runs and
// reconciliation results have their own timestamps. A key that contains the
// tenant's data version built from these therefore never returns stale
// numbers once the version is read again (at most VersionTTL later). The
// cache is derived state: losing it (restart, another task) only costs a
// recomputation (ADR-0002).
type Cache struct {
	MaxEntries int           // default 1024
	MaxAge     time.Duration // safety bound; default 15 minutes
	// VersionTTL is how long a read data version is reused (default 2 s, so a
	// new load is visible within that time); negative: read it every time.
	VersionTTL time.Duration

	mu       sync.Mutex
	entries  map[string]*list.Element
	order    *list.List // front: most recently used
	inflight map[string]*call
	versions map[tenancy.ID]version
	hits     uint64
	misses   uint64
}

type entry struct {
	key     string
	value   any
	created time.Time
}

// version is a recently read data version of a tenant.
type version struct {
	value string
	at    time.Time
}

type call struct {
	done  chan struct{}
	value any
	err   error
}

// NewCache returns an empty cache.
func NewCache(maxEntries int) *Cache {
	return &Cache{MaxEntries: maxEntries}
}

func (c *Cache) init() {
	if c.entries == nil {
		c.entries, c.order, c.inflight = map[string]*list.Element{}, list.New(), map[string]*call{}
	}
}

// Stats returns the number of hits and misses.
func (c *Cache) Stats() (hits, misses uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

// get returns the cached value of key, or computes it once even when many
// requests ask for it at the same time.
func (c *Cache) get(ctx context.Context, key string, compute func(context.Context) (any, error)) (any, error) {
	maxAge, maxEntries := c.MaxAge, c.MaxEntries
	if maxAge <= 0 {
		maxAge = 15 * time.Minute
	}
	if maxEntries <= 0 {
		maxEntries = 1024
	}
	c.mu.Lock()
	c.init()
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*entry)
		if time.Since(e.created) < maxAge {
			c.order.MoveToFront(el)
			c.hits++
			c.mu.Unlock()
			return e.value, nil
		}
		c.order.Remove(el)
		delete(c.entries, key)
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.value, cl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.misses++
	c.mu.Unlock()

	// The first caller's cancellation must not fail the others waiting.
	cl.value, cl.err = compute(context.WithoutCancel(ctx))

	c.mu.Lock()
	delete(c.inflight, key)
	if cl.err == nil {
		c.entries[key] = c.order.PushFront(&entry{key: key, value: cl.value, created: time.Now()})
		for c.order.Len() > maxEntries {
			last := c.order.Back()
			c.order.Remove(last)
			delete(c.entries, last.Value.(*entry).key)
		}
	}
	c.mu.Unlock()
	close(cl.done)
	return cl.value, cl.err
}

// dataVersion identifies what the cost screens read: it changes whenever a
// period is loaded, a source is removed, a run changes state, or a
// reconciliation is recorded.
func dataVersion(ctx context.Context, s *Service, tenant tenancy.ID) (string, error) {
	var v string
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*)::text || '/' || coalesce(max(processed_at)::text, '') FROM ct.source_partitions)
    || '|' || coalesce((SELECT max(updated_at)::text FROM ct.ingest_runs), '')
    || '|' || coalesce((SELECT max(checked_at)::text FROM ct.cost_reconciliation), '')`).Scan(&v)
	})
	return v, err
}

// cached runs compute through the cache when the service has one.
func cached[T any](ctx context.Context, s *Service, tenant tenancy.ID, key string, compute func(context.Context) (T, error)) (T, error) {
	if s.Cache == nil {
		return compute(ctx)
	}
	var zero T
	version, err := s.Cache.version(ctx, tenant, func(ctx context.Context) (string, error) { return dataVersion(ctx, s, tenant) })
	if err != nil {
		return zero, err
	}
	v, err := s.Cache.get(ctx, fmt.Sprintf("%s\x00%s\x00%s", tenant, version, key), func(ctx context.Context) (any, error) {
		return compute(ctx)
	})
	if err != nil {
		return zero, err
	}
	return v.(T), nil
}

func (c *Cache) version(ctx context.Context, tenant tenancy.ID, read func(context.Context) (string, error)) (string, error) {
	c.mu.Lock()
	if c.versions == nil {
		c.versions = map[tenancy.ID]version{}
	}
	ttl := c.VersionTTL
	if ttl == 0 {
		ttl = 2 * time.Second
	}
	if v, ok := c.versions[tenant]; ok && time.Since(v.at) < ttl {
		c.mu.Unlock()
		return v.value, nil
	}
	c.mu.Unlock()
	value, err := read(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.versions[tenant] = version{value: value, at: time.Now()}
	c.mu.Unlock()
	return value, nil
}
