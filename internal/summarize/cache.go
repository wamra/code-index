package summarize

import (
	"context"

	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarycache"
)

// AfterReply is a test hook: it runs after the model answered and before the
// answer is stored.
var AfterReply func()

// ApplyCache stores in the folder db the cached summaries of the items in
// scope that have none by fingerprint. No model is called. It returns how many
// items it filled (hits) and how many the cache did not have (misses). Only
// folder db errors are returned.
func ApplyCache(ctx context.Context, st *store.Store, cache *summarycache.Cache, fingerprint string, kinds []string, sc Scope) (hits, misses int, err error) {
	if !cache.Enabled() {
		return 0, 0, nil
	}
	db := st.DB()
	if _, err := store.BackfillSummaryKeys(ctx, db); err != nil {
		return 0, 0, err
	}
	if len(kinds) == 0 {
		kinds = []string{KindFunction, KindChunk}
	}
	var keys []summarycache.Key
	kindOf := map[string]string{}
	for _, kind := range kinds {
		fromSQL, where, key := from(kind)
		scope, sargs := sc.sql(kind == KindChunk, 2)
		rows, err := db.QueryContext(ctx, `SELECT DISTINCT `+key+` `+fromSQL+` WHERE `+where+
			` AND `+key+` IS NOT NULL AND (m.id IS NULL OR m.status <> 'ok' OR m.fingerprint <> ?1)`+scope,
			append([]any{fingerprint}, sargs...)...)
		if err != nil {
			return 0, 0, err
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return 0, 0, err
			}
			if _, dup := kindOf[k]; !dup {
				kindOf[k] = kind
				keys = append(keys, summarycache.Key{Content: k, Fingerprint: fingerprint})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, 0, err
		}
	}
	found := cache.Get(ctx, keys)
	for _, k := range keys {
		text, ok := found[k]
		if !ok {
			misses++
			continue
		}
		if err := ctx.Err(); err != nil {
			return hits, misses, err
		}
		if err := store.SummaryOK(ctx, db, k.Content, kindOf[k.Content], fingerprint, text); err != nil {
			return hits, misses, err
		}
		hits++
	}
	return hits, misses, nil
}

// BackfillCache copies the folder db's finished summaries that the cache does
// not hold into it, and returns how many it added. Only folder db errors are
// returned.
func BackfillCache(ctx context.Context, st *store.Store, cache *summarycache.Cache) (int, error) {
	if !cache.Enabled() {
		return 0, nil
	}
	rows, err := st.DB().QueryContext(ctx, `SELECT content_key, fingerprint, kind, text, COALESCE(updated_at,'') FROM summaries WHERE status = 'ok' AND text <> ''`)
	if err != nil {
		return 0, err
	}
	var all []summarycache.Row
	for rows.Next() {
		var r summarycache.Row
		if err := rows.Scan(&r.Content, &r.Fingerprint, &r.Kind, &r.Text, &r.UpdatedAt); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, r)
	}
	// closed before the cache is written: no folder db read stays open while
	// the cache waits for its lock
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return cache.Put(ctx, all), nil
}
