package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/search"
	"github.com/wamra/code-index/internal/store"
)

// The index folder is shared with other indexes of the repo, so the log has
// this tool's own name.
func init() { metrics.FileName = "code-metrics.jsonl" }

// metricsFor returns the recorder of st's metrics log (code-metrics.jsonl in the
// folder that holds the database): how the models and search perform, for
// `status` to report. Only the repo's own index is ever measured, never a
// peer's. It is nil, recording nothing, with CODE_INDEX_METRICS=off.
func metricsFor(st *store.Store, errw io.Writer) *metrics.Recorder {
	if st == nil {
		return nil
	}
	r := metrics.New(filepath.Dir(st.Path()), "CODE_INDEX_METRICS")
	if r != nil {
		r.Warn = func(m string) { fmt.Fprintln(errw, m) }
	}
	return r
}

// logSearch notes one answered search in the metrics log: its mode, route,
// timings and the hashed ids of the hits, never the query. The plugin's tools
// run this command, so this is the one place both are measured.
func logSearch(rec *metrics.Recorder, asked, route string, k int, dur time.Duration, timing search.Timing, hits []search.Hit, saving *metrics.Savings) {
	if rec == nil {
		return
	}
	s := metrics.Search{Saving: saving, Mode: asked, Route: route, K: k, Dur: dur, Embedded: timing.Embedded, EmbedDur: timing.Embed}
	for _, h := range hits {
		id := h.ID()
		s.IDs = append(s.IDs, id)
		if len(h.Legs) > 0 {
			if s.Legs == nil {
				s.Legs = map[string][]string{}
			}
			s.Legs[id] = h.Legs
		}
	}
	rec.Search(s)
}

// callerEnv names the variable that says who runs the command (agent, human,
// lab or other); the plugin's tools set it to agent.
const callerEnv = "CODE_INDEX_CALLER"

func stdoutIsTerminal() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// fileSizes is the on-disk size, now, of each distinct file of paths (slash
// paths from the repo root), in the order given; files that cannot be read are
// left out.
func fileSizes(root string, paths []string) []int64 {
	var sizes []int64
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err == nil && fi.Mode().IsRegular() {
			sizes = append(sizes, fi.Size())
		}
	}
	return sizes
}

// savingFor is the savings data of a finished command: the bytes it wrote, the
// baseline of greps search steps that found these files, and who ran it.
func savingFor(cw *metrics.CountingWriter, root string, greps int, paths []string) metrics.Savings {
	b, c := metrics.Baseline(greps, fileSizes(root, paths))
	return metrics.Savings{OutB: cw.N(), BaseB: b, BaseC: c, By: metrics.Caller(callerEnv, stdoutIsTerminal())}
}

// callRec records one graph command in the statistics log when it finishes:
// call set once the answer is known, and flush (deferred) after the output is
// written. A command that fails before set records nothing.
type callRec struct {
	rec   *metrics.Recorder
	op    string
	root  string
	start time.Time
	cw    *metrics.CountingWriter
	set   bool
	n     int
	greps int
	paths []string
}

// newCallRec counts what the command writes to out; the returned writer
// replaces out.
func newCallRec(op string, out io.Writer) (*callRec, io.Writer) {
	cw := metrics.NewCountingWriter(out)
	return &callRec{op: op, start: time.Now(), cw: cw}, cw
}

// open ties the record to the index it answered from; nothing is recorded
// with CODE_INDEX_METRICS=off.
func (c *callRec) open(st *store.Store, root string, errw io.Writer) {
	c.rec, c.root = metricsFor(st, errw), root
}

// answer says how many results the command returned, how many search steps a
// grep would have needed (hops reached, at least 1) and which files the
// answer names, in answer order.
func (c *callRec) answer(n, greps int, paths []string) {
	c.set, c.n, c.greps, c.paths = true, n, greps, paths
	if n == 0 {
		c.paths = nil
	}
}

func (c *callRec) flush() {
	if c.rec == nil || !c.set {
		return
	}
	c.rec.Command(metrics.Cmd{Op: c.op, N: c.n, Dur: time.Since(c.start), Saving: savingFor(c.cw, c.root, c.greps, c.paths)})
}

// searchSaving is the savings data of a finished search: one grep step and the
// distinct files behind the hits, best first.
func searchSaving(cw *metrics.CountingWriter, root string, hits []search.Hit) *metrics.Savings {
	paths := make([]string, 0, len(hits))
	for _, h := range hits {
		paths = append(paths, h.Path)
	}
	s := savingFor(cw, root, 1, paths)
	return &s
}

// logOpened returns the function that notes an open when the command has
// written its output: show and chunks have no baseline, only what they wrote.
// Call it with defer, naming the recorder and the writer now.
func logOpened(rec *metrics.Recorder, cw *metrics.CountingWriter, id string) func() {
	return func() {
		if rec != nil {
			rec.OpenedSaving(metrics.Savings{OutB: cw.N(), By: metrics.Caller(callerEnv, stdoutIsTerminal())}, id)
		}
	}
}
