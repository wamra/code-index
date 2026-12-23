// Package summarize writes one- or two-sentence summaries of the functions
// (symbols) and the chunks of a code index with a provider.Summarizer, under
// the cost guards of the summarize config section. Nothing here runs unless a
// command asks for it: indexing, search and show never call a model.
package summarize

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
)

// PromptVersion is part of the summarizer fingerprint: changing a prompt
// changes it, so existing summaries are re-made on the next run.
var PromptVersion = "p1" // a var only so tests can change it

// Kinds of summaries (the values of --kind and summarize.kinds).
const (
	KindFunction = store.SummaryFunction
	KindChunk    = store.SummaryChunk
)

// Prompts (system messages).
const (
	FunctionPrompt = "You write entries for a code search index. Describe what this function, method or type does in one or two plain sentences: its behavior, what it takes and what it returns, changes or calls. " +
		"Say what the code does, not what it is called: do not repeat its name or signature. No preamble, no markdown, no code, no bullet points."
	ChunkPrompt = "You write entries for a code search index. Describe what this file or code unit is for in one or two plain sentences: its role and the main things it provides or does. " +
		"Say what the code does, not what it is called: do not just repeat its path or name. No preamble, no markdown, no code, no bullet points."
)

// maxSummaryRunes caps a stored summary.
const maxSummaryRunes = 600

// Fingerprint is "<provider>|<model>|<prompt version>", the summarizer that
// made a summary. A summary whose fingerprint differs from the configured one
// is re-made on the next run.
func Fingerprint(c provider.SummarizeConfig) string {
	c = c.Resolved()
	return c.Provider + "|" + c.Model + "|" + PromptVersion
}

// KindsFromConfig maps summarize.kinds (already validated) to the kinds to
// run; an empty list means both.
func KindsFromConfig(names []string) []string {
	if len(names) == 0 {
		return []string{KindFunction, KindChunk}
	}
	var out []string
	for _, k := range []string{KindFunction, KindChunk} {
		for _, n := range names {
			if n == k {
				out = append(out, k)
				break
			}
		}
	}
	return out
}

// ParseKinds reads a --kind value: function, chunk or all.
func ParseKinds(s string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "all":
		return nil, nil
	case KindFunction:
		return []string{KindFunction}, nil
	case KindChunk:
		return []string{KindChunk}, nil
	}
	return nil, fmt.Errorf("unknown --kind %q (want function, chunk or all)", s)
}

// ClipTo keeps the first 3/4 and the last 1/4 of max characters of text longer
// than max characters; max <= 0 means provider.DefaultMaxInputChars.
func ClipTo(text string, max int) string {
	if max <= 0 {
		max = provider.DefaultMaxInputChars
	}
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	head := max * 3 / 4
	return string(r[:head]) + "\n[...]\n" + string(r[len(r)-(max-head):])
}

// ErrLocked means another summarize run holds summarize.lock.
var ErrLocked = errors.New("summarize lock held by another process")

// ErrDailyCap is returned by Run when summarize.max_items_per_day is reached;
// the remaining items stay pending.
type ErrDailyCap struct{ Used, Cap int }

func (e *ErrDailyCap) Error() string {
	return fmt.Sprintf("daily cap reached: %d of %d summaries today (UTC); remaining items stay pending", e.Used, e.Cap)
}

// BreakerThreshold is the number of consecutive item failures with the same
// reason after which a run stops (a request or configuration problem, not bad
// items). TimeoutLimit is the same for consecutive timeouts; timed-out items
// are never marked failed.
const (
	BreakerThreshold = 5
	TimeoutLimit     = 5
)

// BreakerError is returned by Run when BreakerThreshold items in a row failed
// for the same reason.
type BreakerError struct{ Reason string }

func (e *BreakerError) Error() string {
	return fmt.Sprintf("stopping: %d consecutive identical item failures (%s); likely a request or configuration problem", BreakerThreshold, e.Reason)
}

// ErrTimeouts is returned by Run after TimeoutLimit consecutive timeouts.
var ErrTimeouts = errors.New("provider timing out; stopping, items stay pending")
