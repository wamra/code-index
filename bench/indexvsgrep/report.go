package main

import (
	"fmt"
	"io"
	"strings"
)

// KindAgg is one strategy's numbers for one kind of question.
type KindAgg struct {
	Questions    int     `json:"questions"`
	MedianBytes  int     `json:"median_bytes"`
	TotalBytes   int     `json:"total_bytes"`
	MedianTokens int     `json:"median_est_tokens"`
	TotalTokens  int     `json:"total_est_tokens"`
	MedianCalls  int     `json:"median_calls"`
	TotalCalls   int     `json:"total_calls"`
	MedianMillis float64 `json:"median_millis"`
	MeanRecall   float64 `json:"mean_recall"`
	MeanPrec     float64 `json:"mean_precision"` // over questions that cited at least one location
	PrecN        int     `json:"precision_questions"`
	Found        int     `json:"items_found"`
	Expected     int     `json:"items_expected"`
	Empty        int     `json:"questions_with_recall_0"`
}

// Agg holds the strategies of one kind.
type Agg struct {
	Grep     KindAgg `json:"grep"`
	GrepOnly KindAgg `json:"grep_only"`
	Index    KindAgg `json:"index"`
	// IndexReads is the index strategy plus the confirming reads (definition and
	// concept questions); for callers and impact it equals Index.
	IndexReads KindAgg `json:"index_with_reads"`
	// IndexSmaller counts questions where the index output is smaller in bytes;
	// IndexRecallGE where the index recall is at least grep's; GrepRecallGT where
	// grep's recall is higher.
	IndexSmaller   int `json:"index_fewer_bytes"`
	IndexSmallerGO int `json:"index_fewer_bytes_than_grep_only"`
	IndexRecallGE  int `json:"index_recall_ge_grep"`
	GrepRecallGT   int `json:"grep_recall_gt_index"`
}

var kindOrder = []string{"definition", "callers", "impact", "concept", "all"}

func agg(os []*Outcome) KindAgg {
	var a KindAgg
	var bytes, toks, calls []int
	var ms, rec, prec []float64
	for _, o := range os {
		a.Questions++
		bytes = append(bytes, o.Bytes)
		toks = append(toks, o.EstTok)
		calls = append(calls, o.Calls)
		ms = append(ms, o.Millis)
		a.TotalBytes += o.Bytes
		a.TotalTokens += o.EstTok
		a.TotalCalls += o.Calls
		rec = append(rec, o.Score.Recall)
		a.Found += o.Score.Found
		a.Expected += o.Score.Expected
		if o.Score.Found == 0 {
			a.Empty++
		}
		if o.Score.Cited > 0 {
			prec = append(prec, o.Score.Precision)
		}
	}
	a.MedianBytes, a.MedianTokens, a.MedianCalls = medianInt(bytes), medianInt(toks), medianInt(calls)
	a.MedianMillis = medianFloat(ms)
	a.MeanRecall = mean(rec)
	a.MeanPrec = mean(prec)
	a.PrecN = len(prec)
	return a
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// Aggregate groups results by kind, plus "all".
func Aggregate(rs []Result) map[string]*Agg {
	out := map[string]*Agg{}
	for _, k := range kindOrder {
		var g, go_, ix, ir []*Outcome
		n := &Agg{}
		for _, r := range rs {
			if k != "all" && r.Question.Kind != k {
				continue
			}
			g = append(g, r.Grep)
			go_ = append(go_, r.Grep.GrepOnly)
			ix = append(ix, r.Index)
			if r.Index.WithReads != nil {
				ir = append(ir, r.Index.WithReads)
			} else {
				ir = append(ir, r.Index)
			}
			if r.Index.Bytes < r.Grep.Bytes {
				n.IndexSmaller++
			}
			if r.Index.Bytes < r.Grep.GrepOnly.Bytes {
				n.IndexSmallerGO++
			}
			if r.Index.Score.Recall >= r.Grep.Score.Recall {
				n.IndexRecallGE++
			}
			if r.Grep.Score.Recall > r.Index.Score.Recall {
				n.GrepRecallGT++
			}
		}
		if len(g) == 0 {
			continue
		}
		n.Grep, n.GrepOnly, n.Index, n.IndexReads = agg(g), agg(go_), agg(ix), agg(ir)
		out[k] = n
	}
	return out
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

func precStr(o *Outcome) string {
	if o.Score.Cited == 0 {
		return "n/a"
	}
	return pct(o.Score.Precision)
}

func kindPrec(a KindAgg) string {
	if a.PrecN == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%s (%d/%d)", pct(a.MeanPrec), a.PrecN, a.Questions)
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func label(q Question) string {
	if q.Kind == "concept" {
		return short(q.Query, 48)
	}
	return q.Symbol
}

func header(w io.Writer, r *Report, md bool) {
	fmt.Fprintf(w, "date %s, %s/%s, %d CPUs\n", r.Date, r.GOOS, r.GOARCH, r.NumCPU)
	fmt.Fprintf(w, "binary %s (%s)\n", r.Binary, r.Version)
	fmt.Fprintf(w, "grep tool %s (%s); read mode %s, top-K %d, window %d above, the anchor line, %d below\n", r.GrepTool, r.GrepVer, r.ReadMode, r.TopK, r.Before, r.After)
	fmt.Fprintf(w, "repo %s\n", r.Repo)
	if r.IndexLine != "" {
		fmt.Fprintf(w, "index: %s [%.1fs]\n", r.IndexLine, r.IndexSecs)
	}
	for _, d := range r.Doctor {
		fmt.Fprintf(w, "doctor: %s\n", d)
	}
	fmt.Fprintf(w, "tokens are estimated as bytes/4 (rounded up); times are the median of %d runs\n\n", r.Repeat)
}

// WriteText prints plain tables.
func WriteText(w io.Writer, r *Report) {
	header(w, r, false)
	fmt.Fprintln(w, "PER KIND (median bytes / median est. tokens / median calls / mean recall / mean precision)")
	for _, k := range kindOrder {
		a := r.Kinds[k]
		if a == nil {
			continue
		}
		fmt.Fprintf(w, "%-10s n=%d\n", k, a.Grep.Questions)
		row := func(name string, x KindAgg) {
			fmt.Fprintf(w, "  %-10s bytes %6d (total %7d)  tokens %5d (total %6d)  calls %d (total %3d)  ms %7.1f  recall %4s  precision %s\n",
				name, x.MedianBytes, x.TotalBytes, x.MedianTokens, x.TotalTokens, x.MedianCalls, x.TotalCalls, x.MedianMillis, pct(x.MeanRecall), kindPrec(x))
		}
		row("grep", a.Grep)
		row("grep-only", a.GrepOnly)
		row("index", a.Index)
		row("index+reads", a.IndexReads)
	}
	fmt.Fprintln(w, "\nPER QUESTION")
	fmt.Fprintf(w, "%-4s %-10s %-30s | %5s %7s %6s %5s | %7s %6s | %5s %7s %6s %5s | %7s %6s\n", "id", "kind", "question", "g.cal", "g.bytes", "g.rec", "g.pre", "go.byt", "go.rec", "i.cal", "i.bytes", "i.rec", "i.pre", "ir.byt", "ir.rec")
	for _, x := range r.Results {
		g, go_, i := x.Grep, x.Grep.GrepOnly, x.Index
		ir := withReads(i)
		fmt.Fprintf(w, "%-4s %-10s %-30s | %5d %7d %6s %5s | %7d %6s | %5d %7d %6s %5s | %7d %6s\n", x.Question.ID, x.Question.Kind, short(label(x.Question), 30),
			g.Calls, g.Bytes, pct(g.Score.Recall), precStr(g), go_.Bytes, pct(go_.Score.Recall), i.Calls, i.Bytes, pct(i.Score.Recall), precStr(i), ir.Bytes, pct(ir.Score.Recall))
	}
}

func withReads(o *Outcome) *Outcome {
	if o.WithReads != nil {
		return o.WithReads
	}
	return o
}

// WriteMarkdown prints the tables used in BENCHMARKS.md.
func WriteMarkdown(w io.Writer, r *Report) {
	fmt.Fprintln(w, "```text")
	header(w, r, true)
	fmt.Fprintln(w, "```")
	fmt.Fprint(w, "\n### Results per kind\n\n")
	fmt.Fprint(w, "Bytes and tokens are the output the assistant would have to read: grep output plus the lines read for the grep strategy, command output for the index. Tokens are estimated as bytes/4. Recall and precision are macro means over the questions of the kind; precision averages over the questions where the strategy printed at least one location (the count is in brackets).\n\n")
	fmt.Fprintln(w, "| kind | n | strategy | median bytes | total bytes | median est. tokens | total est. tokens | median calls | total calls | median ms | recall | precision |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, k := range kindOrder {
		a := r.Kinds[k]
		if a == nil {
			continue
		}
		row := func(name string, x KindAgg) {
			fmt.Fprintf(w, "| %s | %d | %s | %d | %d | %d | %d | %d | %d | %.0f | %s | %s |\n", k, x.Questions, name,
				x.MedianBytes, x.TotalBytes, x.MedianTokens, x.TotalTokens, x.MedianCalls, x.TotalCalls, x.MedianMillis, pct(x.MeanRecall), kindPrec(x))
		}
		row("grep + reads", a.Grep)
		row("grep output only", a.GrepOnly)
		row("index", a.Index)
		row("index + reads", a.IndexReads)
	}
	fmt.Fprint(w, "\n### Head to head, per kind\n\n")
	fmt.Fprintln(w, "| kind | n | index output smaller than grep + reads | index output smaller than grep output only | index recall >= grep | grep recall > index | items found grep / index / expected | questions with recall 0: grep / index |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|")
	for _, k := range kindOrder {
		a := r.Kinds[k]
		if a == nil {
			continue
		}
		fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %d | %d / %d / %d | %d / %d |\n", k, a.Grep.Questions, a.IndexSmaller, a.IndexSmallerGO, a.IndexRecallGE, a.GrepRecallGT,
			a.Grep.Found, a.Index.Found, a.Grep.Expected, a.Grep.Empty, a.Index.Empty)
	}
	fmt.Fprint(w, "\n### Results per question\n\n")
	fmt.Fprint(w, "`calls` counts commands plus file reads. `rec` is recall, `prec` precision (n/a: nothing cited). `grep-only` is the grep strategy without its read steps; `index+reads` adds the same confirming reads to the index strategy (definition and concept questions; identical to `index` for callers and impact).\n\n")
	fmt.Fprintln(w, "| id | kind | question | expected | grep calls | grep bytes | grep rec | grep prec | grep-only bytes | grep-only rec | index calls | index bytes | index rec | index prec | index+reads bytes | index+reads rec |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, x := range r.Results {
		g, go_, i := x.Grep, x.Grep.GrepOnly, x.Index
		ir := withReads(i)
		fmt.Fprintf(w, "| %s | %s | %s | %d | %d | %d | %s | %s | %d | %s | %d | %d | %s | %s | %d | %s |\n", x.Question.ID, x.Question.Kind,
			strings.ReplaceAll(label(x.Question), "|", "\\|"), len(x.Expected),
			g.Calls, g.Bytes, pct(g.Score.Recall), precStr(g), go_.Bytes, pct(go_.Score.Recall),
			i.Calls, i.Bytes, pct(i.Score.Recall), precStr(i), ir.Bytes, pct(ir.Score.Recall))
	}
}
