package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Task 95's DSN contract. Written before the implementation, per the workflow.
//
// THE DEFECT. store.go:233 composes the DSN by concatenation:
//
//	base := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate"
//
// The caller's path (os.Getenv("MAGO_DB") at cmd/mago-mcp/main.go:20 and
// cmd/dashboard/main.go:21) lands BEFORE the '?' that introduces our
// parameters. Two consequences, both measured on head:
//
//   - A path carrying its own query string SHADOWS ours. The driver reads
//     _txlock with url.Values.Get (modernc.org/sqlite sqlite.go:266), which is
//     first-wins, so MAGO_DB=".../store.db?_txlock=deferred&" reverts the whole
//     of task 94: 30 of 90 barrier-synchronised writes land, 60 are refused in
//     89-582us against a 5000ms budget.
//   - Worse, and independent of WHICH parameter is injected: the appended
//     block's FIRST parameter has its key glued onto the path's '?', so it
//     arrives as "?_pragma" instead of "_pragma" and journal_mode(WAL) is
//     SILENTLY DROPPED. Measured: even a bare '?' as the entire suffix leaves
//     journal_mode=delete.
//
// Neither is visible to task 94's suite, nor to anything else in this package:
// every existing test opens a clean path. That is the gap acceptance criterion
// 3 names — "a test pins the composed DSN, so the parameters cannot be lost by
// a future edit to the concatenation".
//
// THE FIX these tests are written against (design §6) is both halves: compose
// the DSN through net/url so shadowing is structurally impossible for every
// path and every parameter added in future, AND refuse a path that is not a
// filesystem path, so composition cannot silently open a brand-new empty
// database at a file literally named `store.db?_txlock=deferred&`.
//
// ONE DESIGN RECOMMENDATION DELIBERATELY NOT TAKEN. The design floats refusing
// a valid percent-escape (`%[0-9A-Fa-f]{2}`) as well, marked marginal and
// lower confidence. It is not written here, for a reason the design's own §8
// shows: `pct%20.db` appears in §8-A's and §8-C's tables as an ACCEPTED path,
// so adopting the refusal would make those two cells contradict this one.
// Composition already removes the hazard that motivated it — EscapedPath
// re-escapes the '%', so the requested name is taken literally instead of
// silently decoded to a different file — which is asserted below rather than
// refused. The consolidator should weigh that: it is a judgment call, not a
// measurement.

// wantLiveDSN and wantMigrationDSN pin the two DSNs Open builds, verbatim.
//
// They are deterministic. url.Values.Encode() sorts by key and preserves each
// key's insertion order (net/url), so the _pragma values stay in the order the
// composer adds them and _txlock sorts after _pragma. The %28/%29 are Encode()
// escaping '(' and ')'; url.ParseQuery undoes them before the driver executes
// the pragma, and SQLite's own URI parser undoes them again on the filename
// side — verified by the effective-pragma assertions in
// TestOpenRefusesDSNShapedPath/accepted.
//
// This layer alone would NOT catch the defect: a re-keyed "?_pragma" is a
// string-level difference an exact pin sees, but only because it happens to
// change the string. Layer 2 below is what pins the MEANING.
const (
	dsnPinPath       = "/var/lib/mago/store.db"
	wantLiveDSN      = "file:/var/lib/mago/store.db?_pragma=journal_mode%28WAL%29&_pragma=busy_timeout%285000%29&_pragma=foreign_keys%28ON%29&_txlock=immediate"
	wantMigrationDSN = "file:/var/lib/mago/store.db?_pragma=journal_mode%28WAL%29&_pragma=busy_timeout%285000%29&_pragma=foreign_keys%28OFF%29&_txlock=immediate"
)

// driverParse splits a DSN the way modernc.org/sqlite does — conn.go:62 takes
// the FIRST '?' in the string, whoever wrote it — and parses the remainder as a
// query string, which is how sqlite.go:208/266 then reads _pragma and _txlock.
//
// Reading the DSN through the same parser instead of string-matching it is what
// makes layer 2 catch a re-keyed "?_pragma": the key is only visibly wrong once
// you ask the parser for it by name.
func driverParse(t *testing.T, dsn string) (rawPath string, q url.Values) {
	t.Helper()
	if !strings.HasPrefix(dsn, "file:") {
		t.Fatalf("DSN %q does not start with file: — SQLite only applies URI\n"+
			"filename parsing to a DSN that does", dsn)
	}
	i := strings.IndexRune(dsn, '?')
	if i < 0 {
		t.Fatalf("DSN %q carries no query string at all, so every parameter the\n"+
			"store depends on is missing", dsn)
	}
	parsed, err := url.ParseQuery(dsn[i+1:])
	if err != nil {
		t.Fatalf("url.ParseQuery(%q): %v", dsn[i+1:], err)
	}
	return strings.TrimPrefix(dsn[:i], "file:"), parsed
}

// TestDSNCannotBeShadowed is acceptance criterion 3, in two layers.
//
// Layer 1 documents the composed DSN verbatim. Layer 2 is the one that matters:
// it parses the DSN the way the driver does and asserts the EFFECTIVE
// parameters over a table of nasty-but-accepted paths, including that no key
// other than _pragma/_txlock is present. That last clause is what catches a
// re-keyed "?_pragma" — layer 1 would report a diff, but only layer 2 says what
// broke.
func TestDSNCannotBeShadowed(t *testing.T) {
	t.Run("composed DSN, verbatim", func(t *testing.T) {
		if got := dsn(dsnPinPath, "foreign_keys(ON)"); got != wantLiveDSN {
			t.Errorf("live handle DSN\n got %q\nwant %q", got, wantLiveDSN)
		}
		if got := dsn(dsnPinPath, "foreign_keys(OFF)"); got != wantMigrationDSN {
			t.Errorf("migration handle DSN\n got %q\nwant %q", got, wantMigrationDSN)
		}
	})

	// Every path here is one Open ACCEPTS — legal on disk, no '?' and no '#'.
	// Measured on head: a database literally named `amp&_txlock=deferred&.db`
	// runs 90 of 90 barrier-synchronised writes with journal=wal,
	// busy_timeout=5000 and foreign_keys=1, so '&', '=', '(', ')' and spaces are
	// inert. Nothing but a '?' opens a query string.
	t.Run("effective parameters", func(t *testing.T) {
		for _, c := range []struct {
			name string
			path string
			fk   string
		}{
			{"clean absolute", "/var/lib/mago/store.db", "foreign_keys(ON)"},
			{"space", "/tmp/mago/a b.db", "foreign_keys(ON)"},
			{"percent escape", "/tmp/mago/pct%20.db", "foreign_keys(ON)"},
			{"parens", "/tmp/mago/paren(1).db", "foreign_keys(ON)"},
			{"ampersand and equals", "/tmp/mago/amp&_txlock=deferred&.db", "foreign_keys(ON)"},
			{"equals", "/tmp/mago/eq=1.db", "foreign_keys(ON)"},
			// A relative path is the case url.URL{Scheme: "file", Path: p}.String()
			// gets WRONG: it emits file://relative.db, whose "relative.db" reads
			// as a URI AUTHORITY, and the driver refuses it with
			// "invalid uri authority". The composer has to build the prefix
			// itself.
			{"relative", "relative.db", "foreign_keys(ON)"},
			{"migration handle", "/var/lib/mago/store.db", "foreign_keys(OFF)"},
		} {
			t.Run(c.name, func(t *testing.T) {
				composed := dsn(c.path, c.fk)
				rawPath, q := driverParse(t, composed)

				// _txlock is first-wins in the driver (sqlite.go:266), and
				// tx.go:23 is its only consumer: it is what makes the driver
				// emit BEGIN IMMEDIATE, which is what makes busy_timeout mean
				// anything for a writer. One value, ours.
				if got := q["_txlock"]; len(got) != 1 || got[0] != "immediate" {
					t.Errorf("_txlock = %q, want exactly [immediate] — first-wins in the\n"+
						"driver, so a second occurrence is not a tie-break, it is a loss.\n"+
						"DSN: %s", got, composed)
				}

				// _pragma is NOT first-wins: the driver collects every value,
				// sorts them (busy_timeout forced first, then lexicographic) and
				// executes each, so the LAST applied wins. All three of ours must
				// be present and correctly keyed.
				for _, want := range []string{"journal_mode(WAL)", "busy_timeout(5000)", c.fk} {
					if !slicesContains(q["_pragma"], want) {
						t.Errorf("_pragma is missing %q (got %q). A missing journal_mode(WAL)\n"+
							"is the silent half of the defect: the pool runs in rollback-journal\n"+
							"mode, where readers block the writer.\nDSN: %s", want, q["_pragma"], composed)
					}
				}

				// THE CLAUSE THAT CATCHES THE DEFECT. On head, concatenating a
				// path that ends in '?' produces the key "?_pragma" — present in
				// the query string, invisible to the driver, and journal_mode(WAL)
				// is gone with no message. Any key we did not put there is a
				// parameter that either shadows ours or was meant to be ours.
				for key := range q {
					if key != "_pragma" && key != "_txlock" {
						t.Errorf("unexpected DSN key %q (values %q) — the store composes only\n"+
							"_pragma and _txlock. A key like \"?_pragma\" means the path was\n"+
							"concatenated in front of the '?' and our parameter lost its name.\n"+
							"DSN: %s", key, q[key], composed)
					}
				}

				// And the DSN must still name the database the caller asked for:
				// the percent-escape channel (SQLite decodes %XX in a URI
				// filename) silently switches WHICH file is opened, which on an
				// upgrade means a brand-new empty store.
				gotPath, err := url.PathUnescape(rawPath)
				if err != nil {
					t.Fatalf("url.PathUnescape(%q): %v", rawPath, err)
				}
				if gotPath != c.path {
					t.Errorf("DSN names %q (raw %q), want %q — SQLite decodes percent-escapes\n"+
						"in a URI filename, so an unescaped path opens a DIFFERENT file than\n"+
						"MAGO_DB names.\nDSN: %s", gotPath, rawPath, c.path, composed)
				}
			})
		}
	})
}

// slicesContains is a local spelling of slices.Contains, kept local so this
// file adds no import the package does not already carry.
func slicesContains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

// TestOpenRefusesDSNShapedPath is acceptance criterion 2: a MAGO_DB value that
// is not a filesystem path gets a TYPED refusal naming what was wrong with it,
// not a raw driver error and not a silent correction.
//
// What the operator gets today, measured case by case on head:
//
//	?_txlock=deferred&        Open returns nil. journal=delete, _txlock=deferred.
//	                          NO MESSAGE. 30 of 90 contended writes land.
//	?_txlock=deferred         migrate: create schema_migrations: unknown _txlock
//	                          "deferred?_pragma=journal_mode(WAL)"
//	?_pragma=busy_timeout(1)& Open returns nil. busy=1. NO MESSAGE. 30 of 90 land,
//	                          and every refusal clears minRefusalWait, so the one
//	                          guard the suite has is blind to it.
//	?mode=ro&                 migrate: ... unable to open database file (14)
//	?                         Open returns nil. journal=delete. NO MESSAGE.
//	#frag                     Open returns nil and opens `<dir>/store.db` —
//	                          a DIFFERENT FILE from the one MAGO_DB names.
//	:memory:                  Open returns nil and the server starts BROKEN:
//	                          migrations run on the migration handle, the live
//	                          handle gets a fresh private in-memory database, and
//	                          every tool fails with "no such table: tasks (1)".
//	file:<abs>                migrate: ... unable to open database file (14)
//	file::memory:             Open returns nil AND creates a junk file literally
//	                          named `file::memory:` in the process's cwd.
//
// Not one of them names MAGO_DB, and the four worst say nothing at all.
//
// SCOPE NOTE for the consolidator. The '?' and '#' refusals are the brief's
// letter — '?' is the defect and '#' is the same silent-file-switch channel.
// The last three cases (:memory: and a file: prefix) are the design's
// RECOMMENDATIONS under the brief's "whether the path itself needs any other
// validation it currently lacks". They are pre-existing, unchanged by the DSN
// fix either way, and each was verified by execution above. They are written
// here because a path that is not a filesystem path is exactly the class this
// refusal names, but they are a judgment call rather than the brief's letter.
func TestOpenRefusesDSNShapedPath(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		root := t.TempDir()
		for i, c := range []struct {
			name string
			// path builds the MAGO_DB value from a fresh temp dir. The dir is
			// asserted empty afterwards, so "refused" also means "created no
			// database".
			path func(dir string) string
			// wantIn is the offending character or prefix the message must
			// name, beyond the value itself.
			wantIn string
		}{
			// The directory each case gets is named by INDEX, not by the case
			// name: t.TempDir() embeds the subtest name in the directory it
			// creates, and a case named `pct%20.db` would then produce a
			// DIRECTORY containing "%20", which SQLite decodes as well — so the
			// case would fail on its parent directory rather than on the
			// property under test.
			{"txlock shadow", func(d string) string { return filepath.Join(d, "store.db") + "?_txlock=deferred&" }, "?"},
			{"txlock shadow without trailing &", func(d string) string { return filepath.Join(d, "store.db") + "?_txlock=deferred" }, "?"},
			{"busy_timeout shadow", func(d string) string { return filepath.Join(d, "store.db") + "?_pragma=busy_timeout(1)&" }, "?"},
			{"mode=ro", func(d string) string { return filepath.Join(d, "store.db") + "?mode=ro&" }, "?"},
			{"bare question mark", func(d string) string { return filepath.Join(d, "store.db") + "?" }, "?"},
			{"fragment", func(d string) string { return filepath.Join(d, "store.db") + "#frag" }, "#"},
			{"in-memory", func(string) string { return ":memory:" }, ":memory:"},
			// The two forms the drift check found ACCEPTED on this branch, and
			// the reason they are a REGRESSION rather than a pre-existing gap.
			// checkDBPath matches :memory: by exact string (store.go:203), so
			// both pass all four checks; filepath.Clean (store.go:277) then
			// rewrites each to exactly ":memory:", and the check is never
			// re-run. Measured on this branch: `./:memory:` opens, journal is
			// "memory", the migration handle's private database takes the
			// migrations and the live handle gets a fresh empty one, so every
			// tool fails for the session with "no such table: tasks (1)" —
			// which is verbatim the failure the :memory: cell above exists to
			// prevent. main, having no Clean, opens the real relative FILE
			// named ":memory:" (journal=wal), so the composition change is what
			// opened the hole.
			//
			// Two cells, not one: the second proves the hazard is Clean's
			// NORMALISATION and not the "./" prefix specifically, so a fix that
			// special-cased a leading "./" would still be red here.
			//
			// The message must quote the CALLER's value — "./:memory:", not the
			// cleaned ":memory:" — which the shared assertion below already
			// requires. MAGO_DB is what the operator typed; an error naming a
			// string they never wrote sends them grepping their environment for
			// it. Naming the normalised form as well is welcome (the wantIn
			// column asks for ":memory:", which the quoted original happens to
			// contain), so a message that shows both satisfies this.
			{"in-memory behind a dot-slash prefix", func(string) string { return "./:memory:" }, ":memory:"},
			{"in-memory behind a parent traversal", func(string) string { return "x/../:memory:" }, ":memory:"},
			{"file prefix", func(d string) string { return "file:" + filepath.Join(d, "store.db") }, "file:"},
			{"file prefix on in-memory", func(string) string { return "file::memory:" }, "file:"},
		} {
			t.Run(c.name, func(t *testing.T) {
				dir := caseDir(t, root, i, "target")
				// The cwd is where a relative or URI-shaped value lands its junk
				// (`file::memory:` creates a file with that literal name, measured),
				// so run each case in a throwaway cwd. Without this the red run
				// would leave debris in the package directory — which is the lane
				// worktree.
				t.Chdir(caseDir(t, root, i, "cwd"))

				path := c.path(dir)
				st, err := Open(path)
				if st != nil {
					st.Close()
				}
				if err == nil {
					t.Fatalf("Open(%q) succeeded. A value that is not a filesystem path must\n"+
						"be refused, not opened: the parameters it carries silently replace the\n"+
						"store's durability configuration, or the file it names is not the one\n"+
						"the operator asked for", path)
				}
				if !errors.Is(err, ErrBadDBPath) {
					t.Errorf("Open(%q) error is not ErrBadDBPath: %v\n"+
						"A typed sentinel is what lets both main.go files tell an operator\n"+
						"they mistyped MAGO_DB apart from a genuine I/O failure — the same\n"+
						"shape as ErrUnsafeBranch (store.go:369)", path, err)
				}
				if !strings.Contains(err.Error(), path) {
					t.Errorf("Open(%q) error does not quote the offending value: %v\n"+
						"The repo's idiom (scope.go:35-40, tools/lane.go:10-16) names what is\n"+
						"allowed and shows the value that was not", path, err)
				}
				if !strings.Contains(err.Error(), c.wantIn) {
					t.Errorf("Open(%q) error does not name %q, the reason it was refused: %v",
						path, c.wantIn, err)
				}

				// Nothing on disk. On head five of these cases create a
				// database — at a path the operator did not name — and the
				// operator's tasks appear to have vanished.
				assertEmptyDir(t, dir, "the directory MAGO_DB pointed into")
				cwd, wderr := os.Getwd()
				if wderr != nil {
					t.Fatalf("getwd: %v", wderr)
				}
				assertEmptyDir(t, cwd, "the working directory")
			})
		}
	})

	// The negative half. A refusal that swallows a legal filename is a different
	// bug, and the design verified every one of these paths works: '&', '=',
	// '(', ')' and spaces are inert, and '%o' is not a valid escape so
	// `50%off.db` is already taken literally today.
	//
	// pct%20.db is the case that is RED on head: SQLite decodes percent-escapes
	// in a URI filename, so MAGO_DB=".../pct%20.db" today creates and opens
	// ".../pct .db". Composition re-escapes the '%' and the name is taken
	// literally — which is why the %XX refusal the design floats is not written
	// (see the note at the top of this file).
	t.Run("accepted", func(t *testing.T) {
		root := t.TempDir()
		for i, name := range []string{
			"clean.db",
			"a b.db",
			"paren(1).db",
			"amp&_txlock=deferred&.db",
			"eq=1.db",
			"50%off.db",
			"pct%20.db",
		} {
			t.Run(name, func(t *testing.T) {
				dir := caseDir(t, root, i, "")
				path := filepath.Join(dir, name)
				st, err := Open(path)
				if err != nil {
					t.Fatalf("Open(%q) = %v; a legal filename must not be refused", path, err)
				}
				t.Cleanup(func() { st.Close() })

				// It is a working store, not just an opened handle.
				if _, err := st.CreateTask(context.Background(), "accepted path", "", "", "", ""); err != nil {
					t.Fatalf("CreateTask on %q: %v", path, err)
				}

				// The configuration the DSN exists to produce, read back from the
				// connection rather than from the DSN string.
				journal, busy, fk := effectivePragmas(t, st)
				if journal != "wal" {
					t.Errorf("journal_mode on %q = %q, want wal — a dropped journal_mode(WAL)\n"+
						"is the silent half of the defect", path, journal)
				}
				if busy != 5000 {
					t.Errorf("busy_timeout on %q = %d, want 5000", path, busy)
				}
				if fk != 1 {
					t.Errorf("foreign_keys on %q = %d, want 1", path, fk)
				}

				// And it is THIS file, not a percent-decoded neighbour.
				if _, err := os.Stat(path); err != nil {
					ents, _ := os.ReadDir(dir)
					var found []string
					for _, e := range ents {
						found = append(found, e.Name())
					}
					sort.Strings(found)
					t.Errorf("no database at %q after Open (stat: %v); the directory holds %v.\n"+
						"MAGO_DB named one file and the store opened another", path, err, found)
				}
			})
		}
	})
}

// caseDir makes a per-case directory under root, named by INDEX rather than by
// the case's name.
//
// That is load-bearing, not tidiness: t.TempDir() bakes the subtest's name into
// the directory it creates, so a case named `pct%20.db` gets a directory whose
// OWN path carries a percent-escape. SQLite decodes escapes anywhere in a URI
// filename, not just in the last element, so such a case fails with
// "unable to open database file (14)" on its missing parent directory — an
// artifact of the harness that looks exactly like a finding. Keeping every
// nasty character in the filename and none in the directory is what isolates
// the property under test.
func caseDir(t *testing.T, root string, i int, kind string) string {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprintf("%02d%s", i, kind))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make case dir %s: %v", dir, err)
	}
	return dir
}

// effectivePragmas reads back the three settings the DSN exists to establish.
// Per-connection state, so it is read through the pool the store actually uses.
func effectivePragmas(t *testing.T, st *Store) (journal string, busy, foreignKeys int) {
	t.Helper()
	if err := st.db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if err := st.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if err := st.db.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("read foreign_keys: %v", err)
	}
	return journal, busy, foreignKeys
}

// assertEmptyDir fails if dir holds anything. Used to turn "Open was refused"
// into "Open created no database".
func assertEmptyDir(t *testing.T, dir, what string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s (%s): %v", what, dir, err)
	}
	if len(ents) == 0 {
		return
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	t.Errorf("%s (%s) is not empty after a refused Open: %v\n"+
		"A refusal must not leave a database behind — a half-created store at a\n"+
		"path the operator did not name is the silent failure this refusal exists\n"+
		"to prevent", what, dir, names)
}

// TestMigrationHandleKeepsForeignKeysOff covers the one handle whose pragma
// differs from the live one, on the one input where it matters.
//
// Open builds TWO handles from the same base (store.go:242, :255): migrations
// run with foreign_keys(OFF), because SQLite's table-rebuild procedure needs
// DROP TABLE on the old copy not to trip the references pointing at it, and the
// real handle then runs with foreign_keys(ON).
//
// On the live handle an injected foreign_keys is harmless — ours sorts last, so
// it wins. On the MIGRATION handle it is INVERTIBLE, and the cost is a server
// that will not start: with a database seeded at 0004 and a review_reports row
// referencing a task, MAGO_DB=".../old.db?_pragma=foreign_keys(ON)&" fails at
//
//	migrate: apply 0005_design.sql: constraint failed: FOREIGN KEY constraint failed (787)
//
// with 4 migrations recorded — loud (each migration is its own transaction, so
// it rolls back cleanly) but incomprehensible, and it never mentions MAGO_DB.
// Reachable for any rebuild migration: 0003, 0005 and 0015 all DROP TABLE.
//
// Invisible on a fresh database, which is why no existing test sees it: the
// rebuild only trips a reference when there is data to reference.
// design_migration_test.go:68-73 already seeds review_reports and Opens, so the
// FK-OFF requirement itself is covered on a CLEAN path — what is new here is
// the same upgrade under a shadowing value (refused) and under an accepted
// nasty one (completes).
func TestMigrationHandleKeepsForeignKeysOff(t *testing.T) {
	t.Run("accepted nasty path completes the upgrade", func(t *testing.T) {
		path := seedPre0005(t, t.TempDir(), "amp&_txlock=deferred&.db")
		st, err := Open(path)
		if err != nil {
			t.Fatalf("Open(%q) on a database seeded at 0004 = %v; the upgrade must run", path, err)
		}
		t.Cleanup(func() { st.Close() })
		if got, want := migrationsRecorded(t, st.db), len(migrationFiles(t)); got != want {
			t.Errorf("%d of %d migrations recorded after Open on %q; the upgrade stopped short",
				got, want, path)
		}
		if _, err := st.GetTask(context.Background(), 1); err != nil {
			t.Errorf("the seeded task did not survive the rebuild: %v", err)
		}
	})

	t.Run("injected foreign_keys is refused, not left half-migrated", func(t *testing.T) {
		dir := t.TempDir()
		path := seedPre0005(t, dir, "old.db")
		shadowed := path + "?_pragma=foreign_keys(ON)&"

		st, err := Open(shadowed)
		if st != nil {
			st.Close()
		}
		if err == nil {
			t.Fatalf("Open(%q) succeeded", shadowed)
		}
		if !errors.Is(err, ErrBadDBPath) {
			t.Errorf("Open(%q) error is not ErrBadDBPath: %v\n"+
				"On head this is `apply 0005_design.sql: FOREIGN KEY constraint failed (787)` —\n"+
				"an operator cannot read that as \"MAGO_DB has a '?' in it\"", shadowed, err)
		}

		// The database must be untouched: still at 0004, ready to upgrade once
		// MAGO_DB is corrected.
		raw, oerr := sql.Open("sqlite", "file:"+path)
		if oerr != nil {
			t.Fatalf("reopen the seeded database: %v", oerr)
		}
		t.Cleanup(func() { raw.Close() })
		if got := migrationsRecorded(t, raw); got != 4 {
			t.Errorf("%d migrations recorded after the refusal, want the seeded 4 — a refused\n"+
				"Open must not have started migrating", got)
		}
	})
}

// migrationFiles lists the embedded migrations, so the expected count follows
// the directory instead of a number that goes stale.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	return files
}

// migrationsRecorded counts the schema_migrations rows on an arbitrary handle.
func migrationsRecorded(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	return n
}

// seedPre0005 builds a database at migration 0004 inside dir, named base, with
// a task and a review_reports row referencing it — the shape that makes 0005's
// tasks-table rebuild trip a foreign key if the migration handle's
// foreign_keys(OFF) has been inverted. Returns the path.
//
// It applies the real migration files from disk, in order, stopping before
// 0005, the way design_migration_test.go and repo_path_migration_test.go both
// reconstruct a pre-migration production database. Its raw DSN is its own — the
// existing tests build deliberately different ones and must not be routed
// through anything shared.
func seedPre0005(t *testing.T, dir, base string) string {
	t.Helper()
	path := filepath.Join(dir, base)

	// foreign_keys(ON) while seeding, so the rows this leaves behind are
	// FK-consistent — otherwise the migration's own foreign_key_check would be
	// what fails, not the rebuild.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db at %q: %v", path, err)
	}

	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0005" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if len(files) != 4 {
		t.Fatalf("expected 4 pre-0005 migrations, found %v", files)
	}

	if _, err := db.Exec(`CREATE TABLE schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now')))`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range files {
		body, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}

	// The referencing row is the whole point: without it 0005's DROP TABLE has
	// nothing pointing at the old copy and an inverted foreign_keys costs
	// nothing.
	if _, err := db.Exec(`INSERT INTO tasks (subject, brief) VALUES ('seeded before 0005', '')`); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO review_reports
		(task_id, round, checker, verdict, report, stage_log_id)
		VALUES (1, 1, 'security', 'pass', 'seeded report', 1)`); err != nil {
		t.Fatalf("seed review_reports: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	return path
}
