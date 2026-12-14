package main

import (
	"database/sql"
	"path/filepath"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// openRawForTest opens (and creates) a plain SQLite file with full-text search
// registered and no schema applied.
func openRawForTest(path string) (*sql.DB, error) {
	return driver.Open("file:"+filepath.ToSlash(path), func(c *sqlite3.Conn) error { return fts5.Register(c) })
}
