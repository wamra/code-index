package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/workspace"
)

// defaultDB is the database a repo has when nothing is configured.
func defaultDB(root string) string {
	return filepath.Join(root, workspace.DirName, workspace.DefaultDBName)
}

// legacyDB is the default name of releases up to v0.5.0.
func legacyDB(root string) string {
	return filepath.Join(root, workspace.DirName, workspace.LegacyDBName)
}

// sourceDB is the database of root that adoptDefaultDB would move to db: the one at
// the default location, else one under the legacy name, when it is a regular file
// and not db itself.
func sourceDB(root, db string) (string, bool) {
	for _, p := range []string{defaultDB(root), legacyDB(root), filepath.Join(root, workspace.LegacyDirName, workspace.DefaultDBName), filepath.Join(root, workspace.LegacyDirName, workspace.LegacyDBName)} {
		if samePath(p, db) {
			continue
		}
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// sameDir-like comparison for files that may not exist: cleaned paths.
func samePath(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }

// orphanedDefault reports whether the repo has a database at the default
// location in addition to a different configured one (db): the old index that a
// change of paths.db left behind. Not reported when CODE_INDEX_DB is set (a
// per-process override says nothing about the repo's own setting).
func orphanedDefault(root, db string) (string, bool) {
	if os.Getenv("CODE_INDEX_DB") != "" {
		return "", false
	}
	if _, err := os.Lstat(db); err != nil {
		return "", false
	}
	return sourceDB(root, db)
}

// adoption is what adoptDefaultDB did: Notes to show, Transient when a refusal may
// pass by itself (a run holds a lock, the database is in use), so that a caller
// must not create a new database at the target meanwhile.
type adoption struct {
	Notes     []string
	Transient bool
}

// adoptable reports whether adoptDefaultDB would consider moving the default
// database of root to db: it is a regular file, db does not exist, and neither
// CODE_INDEX_DB is set nor is db the default. `index --hook --probe` runs nothing,
// so it only asks this question.
func adoptable(root, db string) bool {
	if os.Getenv("CODE_INDEX_DB") != "" {
		return false
	}
	if _, err := os.Lstat(db); err == nil {
		return false
	}
	_, ok := sourceDB(root, db)
	return ok
}

// adoptDefaultDB keeps the data of a repo whose database setting was changed:
// when the configured database db does not exist and the repo has one at the
// default location <root>/.index/code.db (or the legacy code.sqlite), that file (and its -wal and -shm,
// if any, after a checkpoint) is moved to db, under the run locks, once. It
// returns the notes to show: one line when it moved the index, one when it could
// not and left everything as it was. After a move it adds the database (and its lock
// files) to the repo's info/exclude when it now sits inside the repo.
//
// Only the default location of the same repo is ever a source: the source must
// record no repo or this repo as the root it was built for. An existing target is
// never overwritten. Nothing happens when CODE_INDEX_DB is set (a per-process
// override must not take the repo's index with it), when db is the default, or
// when db exists (then orphanedDefault reports the old one).
func adoptDefaultDB(root, db string) adoption {
	dm := migrateDir(root, db)
	if dm.Transient {
		return dm
	}
	a := adoptFile(root, db)
	a.Notes = append(dm.Notes, a.Notes...)
	return a
}

func adoptFile(root, db string) adoption {
	if !adoptable(root, db) {
		return adoption{}
	}
	def, _ := sourceDB(root, db)
	refuse := func(why string, transient bool) adoption {
		// another process may have moved it meanwhile: then there is nothing to say
		if _, err := os.Lstat(db); err == nil {
			return adoption{}
		}
		if _, err := os.Lstat(def); err != nil {
			return adoption{}
		}
		hint := "move the file yourself, or delete it and run `code-index index` for a new index at " + db
		if transient {
			hint = "try again when that has finished"
		}
		return adoption{Transient: transient, Notes: []string{fmt.Sprintf("the index at %s was not moved to the configured database %s: %s; everything is left as it was (%s)", def, db, why, hint)}}
	}
	// the run locks of the old location: a running index, embed, summarize or automatic run keeps it where it is
	var locks []*filelock.Lock
	defer func() {
		for _, l := range locks {
			l.Release()
		}
	}()
	for _, n := range []string{"index.lock", "auto.lock", "embed.lock", "summarize.lock"} {
		l, err := filelock.Try(filepath.Join(filepath.Dir(def), n))
		if err != nil {
			if err == filelock.ErrLocked {
				return refuse(fmt.Sprintf("%s is held by a running command", n), true)
			}
			return refuse(err.Error(), false)
		}
		locks = append(locks, l)
	}
	built, err := store.CheckpointForMove(def)
	if err != nil {
		return refuse(err.Error(), strings.Contains(err.Error(), "in use") || strings.Contains(err.Error(), "locked"))
	}
	if built != "" && !sameRoot(built, root) {
		return refuse(fmt.Sprintf("it was built for another repo (%s)", built), false)
	}
	dir := filepath.Dir(db)
	fi, statErr := os.Stat(dir)
	if statErr == nil && !fi.IsDir() {
		return refuse(fmt.Sprintf("the target directory %s is a file", dir), false)
	}
	created := statErr != nil
	if created {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return refuse("the target directory cannot be created: "+err.Error(), false)
		}
	}
	// the main file first, the side files after it; a failure puts the moved ones back
	var moved []string
	putBack := func() {
		for _, s := range moved {
			os.Rename(db+s, def+s)
		}
		if created {
			os.Remove(dir)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		from, to := def+suffix, db+suffix
		if suffix != "" {
			if _, err := os.Lstat(from); err != nil {
				continue
			}
		}
		if _, err := os.Lstat(to); err == nil {
			putBack()
			return refuse(fmt.Sprintf("%s already exists", to), false)
		}
		if err := os.Rename(from, to); err != nil {
			putBack()
			return refuse(fmt.Sprintf("it cannot be renamed (another volume?): %v", err), false)
		}
		moved = append(moved, suffix)
	}
	// a database that now sits elsewhere in the repo must not show up in git status
	_, _, _ = workspace.EnsureDBExcluded(root, db)
	if samePath(def, legacyDB(root)) && samePath(db, defaultDB(root)) {
		return adoption{Notes: []string{fmt.Sprintf("the default database is now %s: moved the index from %s to %s (once)", workspace.DefaultDBName, def, db)}}
	}
	return adoption{Notes: []string{fmt.Sprintf("paths.db changed: moved the index from %s to %s (once; the lock and state files stay with the database's directory)", def, db)}}
}

// sameRoot compares two repo roots, resolving symlinks when the paths exist.
func sameRoot(a, b string) bool {
	canon := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		return filepath.Clean(p)
	}
	return canon(a) == canon(b)
}

// migrateDir renames the repo's legacy directory (.Wammy, releases up to v0.5.0)
// to .index once, with everything in it: the database, its side files, the
// repo's config.json. It does nothing when .index exists, when the legacy one is
// not a real directory, when CODE_INDEX_DB is set, or when the configured
// database db lies inside the legacy directory (the user's own path stays valid).
// A running command (a held lock) makes it Transient: nothing moves meanwhile.
func migrateDir(root, db string) adoption {
	old := filepath.Join(root, workspace.LegacyDirName)
	nu := filepath.Join(root, workspace.DirName)
	if os.Getenv("CODE_INDEX_DB") != "" {
		return adoption{}
	}
	if fi, err := os.Lstat(old); err != nil || !fi.IsDir() {
		return adoption{}
	}
	if _, err := os.Lstat(nu); err == nil {
		return adoption{}
	}
	if rel, err := filepath.Rel(old, db); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return adoption{}
	}
	for _, n := range []string{"index.lock", "auto.lock", "embed.lock", "summarize.lock"} {
		l, err := filelock.Try(filepath.Join(old, n))
		if err == filelock.ErrLocked {
			return adoption{Transient: true, Notes: []string{fmt.Sprintf("%s was not renamed to %s: %s is held by a running command; try again when that has finished", old, nu, n)}}
		}
		if err == nil {
			l.Release()
		}
	}
	if err := os.Rename(old, nu); err != nil {
		return adoption{Notes: []string{fmt.Sprintf("%s was not renamed to %s: %v; everything is left as it was", old, nu, err)}}
	}
	_, _ = workspace.EnsureExcluded(root)
	return adoption{Notes: []string{fmt.Sprintf("the index directory is now %s: renamed %s to %s (once)", workspace.DirName, old, nu)}}
}
