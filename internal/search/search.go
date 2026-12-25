package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/wamra/code-index/internal/config"
	"github.com/wamra/code-index/internal/embed"
	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// Modes accepted by Opts.Mode.
const (
	ModeAuto   = "auto"
	ModeVector = "vector"
	ModeFTS    = "fts"
	ModeHybrid = "hybrid"
)

// Opts configures Run.
type Opts struct {
	Mode string
	K    int
	// Kind filters by symbol kind ("function", "class", ..., or "file"); "text" returns
	// body text hits only (windows of	TargetKind string  `json:"target_kind"` // symbol |kind  string // symbol | file | text | text text), see KindText.
	Kind string
	Lang string
	// Path keeps hits by file path: plain text is a substring of the path; text
	// with * ? or [ is a glob; "re:" starts a regular expression (see pathfilter.go).
	Path string
	// goPath is the compiled glob or regular expression of Path (nil for no
	// path and for a plain substring, which SQL matches); set by Run.
	goPath func(string) bool
	// Embedder is nil when none is configured.
	Embedder provider.Embedder
	// NoSummaryVectors turns off the summary vector leg (config embed.summaries false).
	NoSummaryVectors bool
	// NoBody leaves the body text leg out (config index.body_search false).
	NoBody bool
	// Root is the workspace root, used for the stale marker ("" disables it).
	Root string
	// Tuning is the "search" config section; zero fields mean the defaults.
	// K, when positive, wins over Tuning.DefaultK.
	Tuning config.SearchConfig
	Warn   func(string)
	// Timing, when non-nil, receives how long the query embedding took.
	Timing *Timing
	// Explain, when non-nil, records how the search ran (see explain.go). It does
	// not change the ranking or the hits, except that each hit carries its Key.
	Explain *Explain
	// Scope, when not nil, keeps only hits that belong to these symbol ids (see scope.go).
	Scope []int64
	// Centrality adds the call-graph fan-in leg to the rank fusion (see withCentrality).
	Centrality bool
	// scope is Scope prepared by Run.
	scope *scopeState
}

// Timing is what a Run measured about itself.
type Timing struct {
	Embedded bool          // a query embedding was asked for
	Embed    time.Duration // how long that took, failed or not
}

// Hit is one search result: a symbol or a file.
type Hit struct {
	TargetKind string  `json:"target_kind"` // symbol | file
	SymbolID   int64   `json:"symbol_id,omitempty"`
	FileID     int64   `json:"file_id"`
	Name       string  `json:"name"`
	Qualified  string  `json:"qualified_name"`
	Kind       string  `json:"kind"`
	Lang       string  `json:"lang"`
	Path       string  `json:"path"`
	Line       int     `json:"line"`               // 1-based
	EndLine    int     `json:"end_line,omitempty"` // text hits: last line of the window
	Signature  string  `json:"signature,omitempty"`
	MatchLine  int     `json:"match_line,omitempty"` // text hits: line number of the snippet
	Snippet    string  `json:"snippet,omitempty"`    // text hits: the best matching line
	Summary    string  `json:"summary,omitempty"`
	Score      float64 `json:"score"`
	Stale      string  `json:"stale,omitempty"` // "", "modified" or "deleted"
	// Key is ExplainKey, set only when the search ran with Opts.Explain.
	Key string `json:"key,omitempty"`
	// Legs names the legs that found the hit when the search ran more than one
	// ("name", "fts", "body", "vector", "summary_vector"). Empty when one leg
	// answered alone, which the route already says. Not part of the output.
	Legs []string `json:"-"`
}

// ID is the stable name of what the hit is, the one `show` and `chunks` give
// the item they open (see ItemID).
func (h Hit) ID() string { return ItemID(h.Path, h.Qualified) }

// ItemID names a symbol, file or text window by its file and qualified name.
// A file, and a text window (whose name is its file and lines), is its path.
func ItemID(path, qualified string) string {
	if qualified == "" || qualified == path || strings.HasPrefix(qualified, path+":") {
		return path
	}
	return path + "::" + qualified
}

// The legs a candidate was found by, as a bit set.
const (
	legName uint8 = 1 << iota
	legFTS
	legBody
	legVector
	legSummaryVector
	legCentrality
)

var legNames = []string{"name", "fts", "body", "vector", "summary_vector", "centrality"}

// legList names the legs in a bit set.
func legList(m uint8) []string {
	var out []string
	for i, n := range legNames {
		if m&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return out
}

// tag marks every candidate of a leg as found by it.
func tag(cs []cand, leg uint8) []cand {
	for i := range cs {
		cs[i].legs |= leg
	}
	return cs
}

type cand struct {
	kind  string // symbol | file
	id    int64
	score float64
	legs  uint8 // which legs found it (see tag); merged when legs are fused
}

func (c cand) key() string { return fmt.Sprintf("%s:%d", c.kind, c.id) }

func warn(o Opts, format string, a ...any) {
	if o.Warn != nil {
		o.Warn(fmt.Sprintf(format, a...))
	}
}

// candidates is how many candidates each leg fetches to fill k hits (t is resolved).
func candidates(t config.SearchConfig, k int) int {
	return max(t.CandidateMultiplier*k, t.MinCandidates)
}

// knnCandidates is the KNN size for n candidates; a --path filter runs after
// the KNN, so it is widened (t is resolved).
func knnCandidates(t config.SearchConfig, n int, pathFilter bool) int {
	if pathFilter {
		return min(n*t.PathFilterMultiplier, t.PathFilterMax)
	}
	return n
}

// ErrNoVectors means vector search was requested but is not available; the
// message says why.
var ErrNoVectors = errors.New("vector search unavailable")

// Run searches q and returns the hits and the route taken.
func Run(ctx context.Context, st *store.Store, q string, o Opts) ([]Hit, string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, "", errors.New("empty query")
	}
	o.Tuning = o.Tuning.Resolved()
	var err error
	if o.goPath, err = pathMatcher(o.Path); err != nil {
		return nil, "", err
	}
	if o.Scope != nil {
		o.scope = newScope(o.Scope)
	}
	k := o.K
	if k <= 0 {
		k = o.Tuning.DefaultK
	}
	n := candidates(o.Tuning, k)
	mode := o.Mode
	if mode == "" {
		mode = ModeAuto
	}
	db := st.DB()
	routeStart := o.Explain.begin()

	if strings.EqualFold(o.Kind, KindText) {
		// body text only: no embedder, no other leg
		if o.NoBody {
			return nil, "", errors.New("body text search is off (index.body_search is false)")
		}
		if !hasBody(ctx, db) {
			warn(o, "no body text is indexed yet (run `code-index index`)")
		}
		o.Explain.routed(routeStart)
		o.Explain.setReason("--kind text: body text only")
		ranked, err := o.timed("body", "body_chunks", "phrase and word count first, then bm25", func() ([]cand, error) { return bodyLeg(ctx, db, q, n, o) })
		if err != nil {
			return nil, "body", err
		}
		o.Explain.setRanked(ranked, o.Tuning.RRFK)
		hits, err := hydrate(ctx, db, ranked, q, o, k)
		return hits, "body", err
	}

	vecOK, vecWhy := vectorReady(ctx, st, o.Embedder)
	o.Explain.routed(routeStart)

	var ranked []cand
	route := ""
	switch mode {
	case ModeFTS:
		var body bool
		o.Explain.setReason("--mode fts: names and text only")
		ranked, body, err = lexical(ctx, db, q, n, o)
		route = "fts" + bodyLabel(body)
	case ModeVector:
		if !vecOK {
			return nil, "", fmt.Errorf("%w: %s", ErrNoVectors, vecWhy)
		}
		o.Explain.setReason("--mode vector: meaning only")
		var legs [][]cand
		legs, err = vectorLegs(ctx, db, o.Embedder, q, n, o)
		if err == nil {
			fs := o.Explain.begin()
			ranked, route = fuse(o.Tuning.RRFK, legs), vectorRoute(legs)
			o.Explain.fused(fs)
		}
	case ModeHybrid:
		var legs [][]cand
		var l []cand
		var body bool
		o.Explain.setReason("--mode hybrid: names, text and meaning")
		if l, body, err = lexical(ctx, db, q, n, o); err != nil {
			return nil, "", err
		}
		legs = append(legs, l)
		route = "hybrid (fts" + bodyLabel(body)
		if vecOK {
			var vl [][]cand
			if vl, err = vectorLegs(ctx, db, o.Embedder, q, n, o); err != nil {
				if !isDown(err) {
					return nil, "", err
				}
				warn(o, "%s", embedWarning(err, "skipping the vector leg"))
				err = nil
			} else {
				legs = append(legs, vl...)
				route += "+vector"
				if len(vl) > 1 {
					route += "+summaries"
				}
			}
		} else if o.Embedder != nil {
			warn(o, "skipping the vector leg: %s", vecWhy)
		}
		route += ")"
		fs := o.Explain.begin()
		ranked = rrf(o.Tuning.RRFK, legs...)
		o.Explain.fused(fs)
	case ModeAuto:
		words := len(strings.Fields(q))
		shape := fmt.Sprintf("%d words, not identifier-shaped", words)
		if LooksLikeIdentifier(q) {
			shape = fmt.Sprintf("%d word(s), identifier-shaped", words)
			o.Explain.setReason("%s: trigram name search", shape)
			ranked, err = o.timed("name", "symbols", "exact name first, then bm25", func() ([]cand, error) { return nameLeg(ctx, db, q, n, o) })
			if err != nil {
				return nil, "", err
			}
			route = "name"
			if len(ranked) > 0 {
				break
			}
			shape += ", no name matched"
		}
		switch {
		case vecOK:
			o.Explain.setReason("%s: meaning plus body text", shape)
		case o.Embedder != nil:
			o.Explain.setReason("%s: full text (%s)", shape, vecWhy)
		default:
			o.Explain.setReason("%s: full text (no embedder)", shape)
		}
		if vecOK {
			var legs [][]cand
			legs, err = vectorLegs(ctx, db, o.Embedder, q, n, o)
			if err == nil {
				fs := o.Explain.begin()
				ranked, route = fuse(o.Tuning.RRFK, legs), vectorRoute(legs)
				o.Explain.fused(fs)
				// body text is matched literally, which the vectors of names and docs cannot do: it joins the fusion
				var b []cand
				if b, err = o.timed("body", "body_chunks", "phrase and word count first, then bm25", func() ([]cand, error) { return bodyLeg(ctx, db, q, n, o) }); err != nil {
					return nil, "", err
				}
				if len(b) > 0 {
					fs = o.Explain.begin()
					ranked, route = rrf(o.Tuning.RRFK, append(append([][]cand{}, legs...), b)...), route+"+body"
					o.Explain.fused(fs)
				}
				break
			}
			if !isDown(err) {
				return nil, "", err
			}
			warn(o, "%s", embedWarning(err, "using full-text search"))
		} else if o.Embedder != nil {
			warn(o, "using full-text search: %s", vecWhy)
		}
		ranked, err = o.timed("fts", "chunks", "bm25", func() ([]cand, error) { return chunkFTSLeg(ctx, db, q, n, o) })
		route = "fts"
		if err == nil {
			var b []cand
			if b, err = o.timed("body", "body_chunks", "phrase and word count first, then bm25", func() ([]cand, error) { return bodyLeg(ctx, db, q, n, o) }); err == nil && len(b) > 0 {
				fs := o.Explain.begin()
				ranked, route = rrf(o.Tuning.RRFK, ranked, b), route+"+body"
				o.Explain.fused(fs)
			}
		}
	default:
		return nil, "", fmt.Errorf("unknown mode %q (want auto, vector, fts or hybrid)", mode)
	}
	if err != nil {
		return nil, route, err
	}
	if o.Centrality {
		cs := o.Explain.begin()
		fused, leg, cerr := withCentrality(ctx, db, ranked, o)
		if cerr != nil {
			return nil, route, cerr
		}
		if leg != nil {
			o.Explain.leg(legCentralityID, cs, leg, "edges", "weighted fan-in of calls")
			ranked, route = fused, route+"+centrality"
		}
	}
	o.Explain.setRanked(ranked, o.Tuning.RRFK)
	hits, err := hydrate(ctx, db, ranked, q, o, k)
	return hits, route, err
}

// isDown reports whether err leaves search without an embedder: the full-text
// legs still answer.
func isDown(err error) bool {
	return errors.Is(err, provider.ErrDown) || errors.Is(err, provider.ErrRemoteModel) || errors.Is(err, context.DeadlineExceeded)
}

// EmbedTimeoutError means the query embedding did not arrive within
// search.embed_timeout_ms.
type EmbedTimeoutError struct{ After time.Duration }

func (e *EmbedTimeoutError) Error() string {
	return fmt.Sprintf("the embedder timed out after %s", e.After)
}

// Unwrap makes a timeout count as a missing embedder (see isDown).
func (e *EmbedTimeoutError) Unwrap() error { return context.DeadlineExceeded }

// embedWarning is the note that says why a vector leg was skipped.
func embedWarning(err error, what string) string {
	var te *EmbedTimeoutError
	if errors.As(err, &te) {
		return fmt.Sprintf("%s, %s", te, what)
	}
	if errors.Is(err, provider.ErrRemoteModel) {
		return fmt.Sprintf("%v; %s", err, what)
	}
	return fmt.Sprintf("embedder unreachable, %s: %v", what, err)
}

// vectorReady reports whether the vector leg can run, and if not, why.
func vectorReady(ctx context.Context, st *store.Store, e provider.Embedder) (bool, string) {
	if e == nil {
		return false, "no embedder is configured (set embed.enabled in the config file)"
	}
	dims, err := st.VecDims(ctx)
	if err != nil || dims == 0 {
		return false, "no embeddings stored yet (run `code-index index --embed`)"
	}
	if e.Dims() != 0 && e.Dims() != dims {
		return false, fmt.Sprintf("the embedder produces %d dimensions, the index stores %d (run `code-index index --embed` to re-embed)", e.Dims(), dims)
	}
	fp, _ := st.Meta(ctx, "embed_fingerprint")
	if fp != e.Fingerprint() {
		return false, fmt.Sprintf("the index was embedded with %q, the configured embedder is %q (run `code-index index --embed` to re-embed)", fp, e.Fingerprint())
	}
	var n int
	if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`).Scan(&n); err != nil || n == 0 {
		return false, "no embeddings stored yet (run `code-index index --embed`)"
	}
	return true, ""
}

func rrf(rrfK int, legs ...[]cand) []cand {
	score := map[string]float64{}
	first := map[string]cand{}
	found := map[string]uint8{}
	for _, leg := range legs {
		for i, c := range leg {
			score[c.key()] += 1.0 / float64(rrfK+i+1)
			found[c.key()] |= c.legs
			if _, ok := first[c.key()]; !ok {
				first[c.key()] = c
			}
		}
	}
	out := make([]cand, 0, len(score))
	for key, s := range score {
		c := first[key]
		c.score = s
		c.legs = found[key]
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].key() < out[j].key()
	})
	return out
}

// lexical fuses the name leg, the chunk full-text leg and the body text leg; the
// bool says whether the body leg found anything.
func lexical(ctx context.Context, db *sql.DB, q string, n int, o Opts) ([]cand, bool, error) {
	a, err := o.timed("name", "symbols", "exact name first, then bm25", func() ([]cand, error) { return nameLeg(ctx, db, q, n, o) })
	if err != nil {
		return nil, false, err
	}
	b, err := o.timed("fts", "chunks", "bm25", func() ([]cand, error) { return chunkFTSLeg(ctx, db, q, n, o) })
	if err != nil {
		return nil, false, err
	}
	c, err := o.timed("body", "body_chunks", "phrase and word count first, then bm25", func() ([]cand, error) { return bodyLeg(ctx, db, q, n, o) })
	if err != nil {
		return nil, false, err
	}
	fs := o.Explain.begin()
	out := rrf(o.Tuning.RRFK, a, b, c)
	o.Explain.fused(fs)
	return out, len(c) > 0, nil
}

// bodyLabel is the part of a route that says the body text leg took part.
func bodyLabel(used bool) string {
	if used {
		return "+body"
	}
	return ""
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// filters renders the kind / lang / path filters on the aliases f (files) and
// kindExpr (the SQL expression for the symbol kind).
func filters(o Opts, kindExpr string, args *[]any) string {
	var sb strings.Builder
	if o.Kind != "" {
		sb.WriteString(` AND ` + kindExpr + ` = ?`)
		*args = append(*args, strings.ToLower(o.Kind))
	}
	if o.Lang != "" {
		sb.WriteString(` AND f.lang = ?`)
		*args = append(*args, o.Lang)
	}
	if o.Path != "" && o.goPath == nil {
		sb.WriteString(` AND f.path LIKE ? ESCAPE '\'`)
		*args = append(*args, "%"+likeEscape(o.Path)+"%")
	}
	return sb.String()
}

func quoteFTS(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// nameLeg searches name_fts (trigram over name, qualified name and path).
// Exact name matches rank first, then exact qualified-name matches, then BM25
// with the name column weighted highest. Trigram needs at least 3 characters
// per term; shorter terms are dropped.
func nameLeg(ctx context.Context, db *sql.DB, q string, n int, o Opts) ([]cand, error) {
	var terms []string
	for _, t := range strings.Fields(q) {
		if len([]rune(t)) >= 3 {
			terms = append(terms, quoteFTS(t))
			if len(terms) == o.Tuning.MaxTerms {
				break
			}
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	args := []any{strings.ToLower(q), strings.ToLower(q), strings.Join(terms, " AND ")}
	where := filters(o, "s.kind", &args)
	where += o.scopeAnd("s.id", &args)
	args = append(args, widen(o.Tuning, n, o))
	rows, err := db.QueryContext(ctx, `SELECT s.id, -bm25(name_fts, 10.0, 5.0, 1.0), f.path
FROM name_fts JOIN symbols s ON s.id = name_fts.rowid JOIN files f ON f.id = s.file_id
WHERE name_fts MATCH ?3`+where+`
ORDER BY (lower(s.name) = ?1) DESC, (lower(s.qualified_name) = ?2) DESC, bm25(name_fts, 10.0, 5.0, 1.0), s.id
LIMIT ?`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, fmt.Errorf("name search: %w", err)
	}
	out, err := scanCands(rows, "symbol", o)
	return tag(capTo(out, n), legName), err
}

// scanCands reads (id, score, path) rows and keeps those whose path passes the
// Go path filter.
func scanCands(rows *sql.Rows, kind string, o Opts) ([]cand, error) {
	defer rows.Close()
	var out []cand
	for rows.Next() {
		c := cand{kind: kind}
		var p string
		if err := rows.Scan(&c.id, &c.score, &p); err != nil {
			return nil, err
		}
		if o.keepPath(p) {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

var wordRe = regexp.MustCompile(`[\p{L}\p{N}_]+`)

var stopwords = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "to": true, "in": true, "on": true, "for": true,
	"by": true, "and": true, "or": true, "that": true, "which": true, "with": true, "is": true,
	"are": true, "it": true, "this": true, "what": true, "how": true, "does": true, "do": true,
}

// ftsTokens splits q into the lowercase words FTS5's unicode61 tokenizer
// would see, minus stopwords. Underscores split words, as unicode61 does.
func ftsTokens(q string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range wordRe.FindAllString(q, -1) {
		for _, t := range strings.FieldsFunc(w, func(r rune) bool { return r == '_' || !(unicode.IsLetter(r) || unicode.IsDigit(r)) }) {
			t = strings.ToLower(t)
			if len([]rune(t)) < 2 || stopwords[t] || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// chunkFTSLeg is BM25 over chunk_fts (unicode61) with OR semantics.
func chunkFTSLeg(ctx context.Context, db *sql.DB, q string, n int, o Opts) ([]cand, error) {
	toks := ftsTokens(q)
	if o.Tuning.MaxTerms > 0 && len(toks) > o.Tuning.MaxTerms {
		toks = toks[:o.Tuning.MaxTerms]
	}
	if len(toks) == 0 {
		return nil, nil
	}
	for i, t := range toks {
		toks[i] = quoteFTS(t)
	}
	args := []any{strings.Join(toks, " OR ")}
	where := filters(o, "COALESCE(s.kind, c.target_kind)", &args)
	where += o.scopeAnd(chunkSym, &args)
	args = append(args, widen(o.Tuning, n, o))
	rows, err := db.QueryContext(ctx, `SELECT c.id, -bm25(chunk_fts), f.path
FROM chunk_fts JOIN chunks c ON c.id = chunk_fts.rowid JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE chunk_fts MATCH ?`+where+`
ORDER BY bm25(chunk_fts), c.id LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("full-text search: %w", err)
	}
	defer rows.Close()
	var chunks []cand
	for rows.Next() {
		var c cand
		var p string
		if err := rows.Scan(&c.id, &c.score, &p); err != nil {
			return nil, err
		}
		if o.keepPath(p) {
			chunks = append(chunks, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	chunks = tag(capTo(chunks, n), legFTS)
	// Summary text is searched too. With no summary matching, the chunk ranking
	// is returned untouched.
	sums, err := summaryFTSLeg(ctx, db, strings.Join(toks, " OR "), n, o)
	if err != nil {
		return nil, err
	}
	if len(sums) > 0 {
		chunks = rrf(o.Tuning.RRFK, chunks, tag(sums, legFTS)) // summary text is part of the full-text leg
		o.Explain.summaryText()
	}
	return chunksToTargets(ctx, db, chunks)
}

// summaryFTSLeg is BM25 over summary_fts, mapped to the chunks the summaries
// describe (a summary and its chunks share a content key).
func summaryFTSLeg(ctx context.Context, db *sql.DB, match string, n int, o Opts) ([]cand, error) {
	args := []any{match}
	where := filters(o, "COALESCE(s.kind, c.target_kind)", &args)
	where += o.scopeAnd(chunkSym, &args)
	args = append(args, widen(o.Tuning, n, o))
	rows, err := db.QueryContext(ctx, `SELECT c.id, -bm25(summary_fts), f.path
FROM summary_fts JOIN summaries m ON m.id = summary_fts.rowid AND m.status = 'ok'
JOIN chunks c ON c.summary_key = m.content_key JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE summary_fts MATCH ?`+where+`
ORDER BY bm25(summary_fts), c.id LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("summary search: %w", err)
	}
	out, err := scanCands(rows, "", o)
	return capTo(out, n), err
}

// chunksToTargets maps chunk ids to (symbol|file, id) candidates keeping order.
func chunksToTargets(ctx context.Context, db *sql.DB, chunks []cand) ([]cand, error) {
	out := make([]cand, 0, len(chunks))
	seen := map[string]int{}
	for _, c := range chunks {
		var tk string
		var tid int64
		if err := db.QueryRowContext(ctx, `SELECT target_kind, target_id FROM chunks WHERE id=?`, c.id).Scan(&tk, &tid); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		t := cand{kind: tk, id: tid, score: c.score, legs: c.legs}
		if tk != "symbol" && tk != "file" {
			continue // module-level summaries are not produced yet
		}
		if i, ok := seen[t.key()]; ok {
			out[i].legs |= t.legs // another chunk of the same target: the legs add up
			continue
		}
		seen[t.key()] = len(out)
		out = append(out, t)
	}
	return out, nil
}

// fuse merges the vector legs: one leg is returned as it is (its cosine
// scores), several are fused by reciprocal rank like every other set of legs.
func fuse(rrfK int, legs [][]cand) []cand {
	if len(legs) == 1 {
		return legs[0]
	}
	return rrf(rrfK, legs...)
}

// vectorRoute names the route of the vector legs.
func vectorRoute(legs [][]cand) string {
	if len(legs) > 1 {
		return "vector+summaries"
	}
	return "vector"
}

// vectorLegs embeds q once and returns the legs that need the vector: the KNN
// over chunk_vec and, when summary vectors exist for this embedder, the KNN over
// summary_vec mapped back to the chunks the summaries describe. The summary leg
// is left out, without a message, when it is switched off, when no summary has a
// vector or when it fails: only a failing chunk leg or embedder is an error.
func vectorLegs(ctx context.Context, db *sql.DB, e provider.Embedder, q string, n int, o Opts) ([][]cand, error) {
	wait := time.Duration(o.Tuning.EmbedTimeoutMS) * time.Millisecond
	ectx, cancel := context.WithTimeout(ctx, wait)
	start := time.Now()
	v, err := embed.Query(ectx, e, q)
	if o.Timing != nil {
		o.Timing.Embedded, o.Timing.Embed = true, time.Since(start)
	}
	o.Explain.embedDone(e, time.Since(start), v, err)
	timedOut := ectx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		if timedOut {
			return nil, &EmbedTimeoutError{After: wait}
		}
		return nil, err
	}
	chunks, err := o.timed("vector", store.ChunkVecTable, "exact L2", func() ([]cand, error) { return chunkVecLeg(ctx, db, v, n, o) })
	if err != nil {
		return nil, err
	}
	legs := [][]cand{chunks}
	sumStart := o.Explain.begin()
	if sums := summaryVecLeg(ctx, db, v, e.Fingerprint(), n, o); len(sums) > 0 {
		legs = append(legs, sums)
		o.Explain.leg("summary_vector", sumStart, sums, store.SummaryVecTable, "exact L2")
	}
	return legs, nil
}

// chunkVecLeg ranks chunk_vec exactly by L2 distance (store.Nearest); the kind
// and lang filters select the vectors compared, the path filter runs afterwards.
func chunkVecLeg(ctx context.Context, db *sql.DB, v []float32, n int, o Opts) ([]cand, error) {
	knn := knnCandidates(o.Tuning, n, o.Path != "")
	if o.goPath != nil {
		knn = max(knn, widen(o.Tuning, n, o))
	}
	f := store.VecFilter{}
	if o.Kind != "" {
		f.Kind = store.MetaText(strings.ToLower(o.Kind))
	}
	if o.Lang != "" {
		f.Lang = store.MetaText(o.Lang)
	}
	if o.scope != nil {
		ids, err := o.scopeChunks(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("vector search: %w", err)
		}
		f.IDs = ids
	}
	near, scanned, err := store.NearestScanned(ctx, db, store.ChunkVecTable, v, knn, f)
	o.Explain.scanned(store.ChunkVecTable, scanned)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	chunks := make([]cand, len(near))
	for i, n := range near {
		chunks[i] = cand{id: n.ID, score: 1 - n.Distance, legs: legVector}
	}
	if o.goPath != nil {
		// the KNN knows no paths: filter its candidates here and cut back to n
		if chunks, err = filterChunks(ctx, db, chunks, o); err != nil {
			return nil, err
		}
		chunks = capTo(chunks, n)
	}
	return chunksToTargets(ctx, db, chunks)
}

// summaryVecLeg is the KNN over summary_vec (vectors made with embedder
// fingerprint fp), mapped to the chunks that carry each summary (they share its
// content key), nearest summary first, then to their symbols and files. The
// kind, lang and path filters run on the mapped rows, so the KNN is widened
// when one is set. nil when there is nothing to add.
func summaryVecLeg(ctx context.Context, db *sql.DB, v []float32, fp string, n int, o Opts) []cand {
	if o.NoSummaryVectors {
		return nil
	}
	var have int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM summary_embeds WHERE embed_fingerprint = ? AND embedded_at <> 'failed'`, fp).Scan(&have); err != nil || have == 0 {
		return nil
	}
	knn := knnCandidates(o.Tuning, n, o.Path != "" || o.Kind != "" || o.Lang != "")
	if o.goPath != nil {
		knn = max(knn, widen(o.Tuning, n, o))
	}
	sf := store.VecFilter{}
	if o.scope != nil {
		ids, err := o.scopeSummaries(ctx, db)
		if err != nil {
			return nil
		}
		sf.IDs = ids
	}
	near, scanned, err := store.NearestScanned(ctx, db, store.SummaryVecTable, v, knn, sf)
	o.Explain.scanned(store.SummaryVecTable, scanned)
	if err != nil || len(near) == 0 {
		return nil
	}
	// the neighbours join the rest as a table of (rowid, distance)
	vals := make([]string, len(near))
	args := make([]any, 0, 2*len(near)+1)
	for i, nb := range near {
		vals[i] = "(?, ?)"
		args = append(args, nb.ID, nb.Distance)
	}
	args = append(args, fp)
	where := filters(o, "COALESCE(s.kind, c.target_kind)", &args)
	where += o.scopeAnd(chunkSym, &args)
	args = append(args, widen(o.Tuning, n, o))
	rows, err := db.QueryContext(ctx, `WITH knn(rowid, distance) AS (VALUES `+strings.Join(vals, ", ")+`)
SELECT c.id, knn.distance, f.path
FROM knn JOIN summary_embeds e ON e.summary_id = knn.rowid AND e.embed_fingerprint = ? AND e.embedded_at <> 'failed'
JOIN summaries m ON m.id = e.summary_id AND m.status = 'ok'
JOIN chunks c ON c.summary_key = m.content_key JOIN files f ON f.id = c.file_id
LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
WHERE 1 = 1`+where+`
ORDER BY knn.distance, c.id LIMIT ?`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var chunks []cand
	for rows.Next() {
		var c cand
		var d float64
		var p string
		if err := rows.Scan(&c.id, &d, &p); err != nil {
			return nil
		}
		c.score = 1 - d
		if o.keepPath(p) {
			chunks = append(chunks, c)
		}
	}
	if rows.Err() != nil {
		return nil
	}
	chunks = tag(capTo(chunks, n), legSummaryVector)
	out, err := chunksToTargets(ctx, db, chunks)
	if err != nil {
		return nil
	}
	return out
}

// chunkFTSLeg and nameLeg already apply every filter in SQL; the vector leg's
// path filter is applied here, and stale markers are computed.
func hydrate(ctx context.Context, db *sql.DB, ranked []cand, q string, o Opts, k int) ([]Hit, error) {
	defer o.Explain.hydrated(o.Explain.begin())
	var hits []Hit
	// more than one leg found candidates: each hit says which legs found it
	var union uint8
	for _, c := range ranked {
		union |= c.legs
	}
	multi := union&(union-1) != 0
	textShown := map[int64][][2]int{} // file id -> line ranges of the text hits already listed
	for _, c := range ranked {
		if len(hits) >= k {
			break
		}
		if !o.inScope(c) {
			continue
		}
		var h Hit
		var mtime, size int64
		var sha string
		var sig, doc sql.NullString
		var err error
		switch c.kind {
		case "symbol":
			h.TargetKind = "symbol"
			h.SymbolID = c.id
			err = db.QueryRowContext(ctx, `SELECT s.name, s.qualified_name, s.kind, s.start_line, s.signature, s.doc,
				f.id, f.path, f.lang, COALESCE(f.mtime,0), COALESCE(f.size,0), f.sha256
				FROM symbols s JOIN files f ON f.id = s.file_id WHERE s.id = ?`, c.id).
				Scan(&h.Name, &h.Qualified, &h.Kind, &h.Line, &sig, &doc, &h.FileID, &h.Path, &h.Lang, &mtime, &size, &sha)
			h.Line++
		case "text":
			var start int
			var found bool
			mtime, size, sha, start, found, err = bodyHit(ctx, db, c.id, q, &h)
			if err == nil && !found {
				err = sql.ErrNoRows
			}
			if err == nil && o.scope != nil && !o.matchInScope(ctx, db, h.FileID, h.MatchLine) {
				continue // the window overlaps the scope but the line that matched lies outside it
			}
			if err == nil {
				// overlapping windows repeat each other: a window whose best line lies in a window
				// already listed adds nothing, and a file shows at most bodyPerFile windows
				seen := textShown[h.FileID]
				dup := len(seen) >= bodyPerFile
				for _, r := range seen {
					dup = dup || (h.MatchLine >= r[0] && h.MatchLine <= r[1])
				}
				if dup {
					continue
				}
				textShown[h.FileID] = append(seen, [2]int{start, h.EndLine})
			}
		case "file":
			h.TargetKind = "file"
			h.Kind = "file"
			h.Line = 1
			err = db.QueryRowContext(ctx, `SELECT id, path, lang, COALESCE(mtime,0), COALESCE(size,0), sha256 FROM files WHERE id = ?`, c.id).
				Scan(&h.FileID, &h.Path, &h.Lang, &mtime, &size, &sha)
			h.Name, h.Qualified = h.Path, h.Path
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if o.goPath != nil {
			if !o.goPath(h.Path) {
				continue
			}
		} else if o.Path != "" && !strings.Contains(h.Path, o.Path) {
			continue
		}
		if o.Kind != "" && !strings.EqualFold(h.Kind, o.Kind) {
			continue
		}
		if o.Lang != "" && h.Lang != o.Lang {
			continue
		}
		h.Signature = sig.String
		h.Score = c.score
		if multi {
			h.Legs = legList(c.legs)
		}
		if c.kind == "symbol" {
			h.Summary = firstLine(store.SymbolSummary(ctx, db, c.id))
		} else if c.kind == "text" {
			// no summary for a window of text
		} else {
			h.Summary = firstLine(store.FileSummary(ctx, db, c.id))
		}
		if o.Root != "" {
			h.Stale = Staleness(o.Root, h.Path, mtime, size, sha)
		}
		if o.Explain != nil {
			h.Key = h.ExplainKey()
			o.Explain.hit(c)
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Staleness compares the file on disk with what was indexed: "deleted" when it
// is gone, "modified" when its content hash differs, "" otherwise. The hash is
// only computed when size or mtime differ.
func Staleness(root, rel string, mtime, size int64, sha string) string {
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(p)
	if err != nil {
		return "deleted"
	}
	if info.Size() == size && info.ModTime().UnixNano() == mtime {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "deleted"
	}
	if hashHex(data) != sha {
		return "modified"
	}
	return ""
}
