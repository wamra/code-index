//go:build bddhooks

// The binary the behaviour tests of the summary cache build (test/summarycache)
// has extra entry points and pause points. None of this is in a release.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wamra/code-index/internal/provider"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarize"
	"github.com/wamra/code-index/internal/summarycache"

	"github.com/ncruces/go-sqlite3/driver"
)

func init() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "bdd-extract":
			bddExtract(os.Args[2])
			os.Exit(0)
		case "bdd-hold":
			bddHold(os.Args[2], os.Args[3], len(os.Args) > 4)
		}
	}
	if v := os.Getenv("CODE_INDEX_BDD_HTTP_TIMEOUT"); v != "" {
		provider.RequestTimeout, _ = time.ParseDuration(v)
	}
	if v := os.Getenv("CODE_INDEX_BDD_PROMPT_VERSION"); v != "" {
		summarize.PromptVersion = v
	}
	// CODE_INDEX_BDD_PAUSE=<point>=<marker>: at the point the process writes the
	// marker file and waits to be killed. At "cache-wait" it goes on, into the
	// wait for a lock another process holds.
	point, marker, ok := strings.Cut(os.Getenv("CODE_INDEX_BDD_PAUSE"), "=")
	if !ok {
		return
	}
	mark := func() { _ = os.WriteFile(marker, []byte(point), 0o600) }
	stop := func() {
		mark()
		for {
			time.Sleep(time.Hour)
		}
	}
	switch point {
	case "after-reply":
		summarize.AfterReply = stop
	case "cache-insert":
		summarycache.BeforeInsert = stop
	case "cache-commit":
		summarycache.BeforeCommit = stop
	case "cache-wait":
		summarycache.BeforeInsert = mark
	case "store-commit":
		store.BeforeSummaryCommit = stop
	case "prune-commit":
		store.BeforePruneCommit = stop
	default:
		fmt.Fprintln(os.Stderr, "unknown pause point", point)
		os.Exit(3)
	}
}

// bddExtract reads files of "#item KIND NAME | SIGNATURE | DOC" ... "#end"
// blocks and prints one symbol record per block.
func bddExtract(listFile string) {
	list, err := os.ReadFile(listFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stdout)
	for _, file := range strings.Split(string(list), "\n") {
		file = strings.TrimRight(file, "\r")
		f, err := os.Open(file)
		if err != nil {
			continue
		}
		var rec map[string]any
		sc := bufio.NewScanner(f)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if rest, ok := strings.CutPrefix(line, "#item "); ok {
				p := strings.SplitN(rest, "|", 3)
				kind, name, _ := strings.Cut(strings.TrimSpace(p[0]), " ")
				rec = map[string]any{"t": "symbol", "file": file, "kind": kind, "name": name, "qualified": name,
					"signature": strings.TrimSpace(p[1]), "doc": strings.TrimSpace(p[2]), "line": n}
			} else if line == "#end" && rec != nil {
				rec["endLine"] = n
				_ = enc.Encode(rec)
				rec = nil
			}
		}
		f.Close()
	}
}

// bddHold takes the write lock of the cache, writes the marker and waits to be
// killed; with insert it leaves one uncommitted row.
func bddHold(path, marker string, insert bool) {
	db, err := driver.Open("file:" + path + "?_txlock=immediate&_pragma=busy_timeout(5000)")
	if err == nil {
		tx, terr := db.BeginTx(context.Background(), nil)
		if err = terr; err == nil && insert {
			_, err = tx.Exec(`INSERT INTO summaries VALUES ('held','held','function','held','held')`)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.WriteFile(marker, []byte("held"), 0o600)
	for {
		time.Sleep(time.Hour)
	}
}
