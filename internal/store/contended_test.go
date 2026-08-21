package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// Task 94's contract for IsContended, the classifier that lets internal/tools
// tell a lock conflict apart from a real database failure. Written before the
// implementation, per the workflow.
//
// WHY THE CASES ARE SYNTHETIC, and what that requires of the implementation.
//
// The condition surfaces under TWO different result codes, both observed live
// during the investigation: SQLITE_BUSY (5) about 98% of the time, and
// SQLITE_BUSY_SNAPSHOT (517) about 1.8% (1112-1215 of 62k-68k failures). They
// are the same condition — sqlite3ApiExit masks the return with db->errMask
// (default 0xFF) and 517 & 0xFF == 5 — but the driver stores the RAW code in
// Error.code and appends " (SQLITE_BUSY)" to the message only when the code is
// exactly 5. Hence two message forms, and hence the requirement: a classifier
// must MASK (Code() & 0xFF == 5), never compare (Code() == 5), or it silently
// misses ~2% of real contention.
//
// 517 cannot be produced on demand — it appeared only with a concurrent
// multi-statement reader and never in 2200 writer-only trials — so pinning the
// mask needs a constructed error. And a *sqlite.Error CANNOT be constructed
// outside the driver; its fields are unexported and there is no constructor:
//
//	vet: cannot refer to unexported field msg in struct literal of type sqlite.Error
//
// So the cases below use a stand-in that reproduces the driver's error
// BEHAVIOUR — a Code() int method. THIS CONSTRAINS THE IMPLEMENTATION: IsContended
// must classify via errors.As against an interface{ Code() int }, not via a type
// assertion on the concrete *sqlite.Error. Verified that both the real driver
// error and this stand-in satisfy that interface through errors.As, wrapped and
// unwrapped. A convenient side effect: internal/store keeps its blank driver
// import and never needs to name the driver package.

// codedError stands in for the driver's error type: the same Code() behaviour
// with a code and message this test chooses.
type codedError struct {
	msg  string
	code int
}

func (e *codedError) Error() string { return e.msg }
func (e *codedError) Code() int     { return e.code }

// TestIsContended is the table over the codes that mean contention and the
// near misses that do not.
func TestIsContended(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		// The two codes actually observed, with the two message forms the
		// driver really produces.
		{"SQLITE_BUSY (5)",
			&codedError{"database is locked (5) (SQLITE_BUSY)", 5}, true},
		{"SQLITE_BUSY_SNAPSHOT (517), no suffix in the message",
			&codedError{"database is locked (517)", 517}, true},

		// The rest of the SQLITE_BUSY family. Same low byte, so masking covers
		// them; a Code() == 5 implementation misses every one.
		{"SQLITE_BUSY_RECOVERY (261)", &codedError{"database is locked (261)", 261}, true},
		{"SQLITE_BUSY_TIMEOUT (773)", &codedError{"database is locked (773)", 773}, true},

		// Wrapped, because the store wraps errors on their way out and
		// errors.As must walk the chain.
		{"wrapped SQLITE_BUSY_SNAPSHOT",
			fmt.Errorf("record finding: %w", &codedError{"database is locked (517)", 517}), true},

		// Near misses. 275 is SQLITE_CONSTRAINT_CHECK, hit accidentally by a
		// bad class value; 19 is its base code; 6 is SQLITE_LOCKED, a
		// different condition with an adjacent name.
		{"SQLITE_CONSTRAINT_CHECK (275)",
			&codedError{"constraint failed: CHECK constraint failed (275)", 275}, false},
		{"SQLITE_CONSTRAINT (19)", &codedError{"constraint failed (19)", 19}, false},
		{"SQLITE_LOCKED (6)", &codedError{"database table is locked (6)", 6}, false},
		{"code 0", &codedError{"no error", 0}, false},

		// These two pin the mask's WIDTH, which the four near misses above
		// cannot: their low three bits are 3, 3, 6 and 0, so a narrowed mask
		// survives every one of them. Arithmetic, not opinion —
		//
		//	13 & 0x07 == 5   so &0x07 makes a FULL DISK contention
		//	21 & 0x0F == 5   so &0x0F makes MISUSE contention
		//
		// and the positive rows cannot catch either narrowing, because 5, 261,
		// 517 and 773 all keep a low byte of 5 under any mask down to three
		// bits. A full disk is the EXACT example tools.go:109 names as a genuine
		// db-error; misclassifying it tells a caller whose disk is full to retry,
		// and that there is nothing in the logs to find.
		{"SQLITE_FULL (13)", &codedError{"database or disk is full (13)", 13}, false},
		{"SQLITE_MISUSE (21)",
			&codedError{"library routine called out of sequence (21)", 21}, false},

		// A message that LOOKS like contention but carries a non-BUSY code.
		// This forbids classifying on the error text: the two real forms differ
		// in their suffix, so text matching would be both fragile and wrong.
		{"contention-shaped message, constraint code",
			&codedError{"database is locked (5) (SQLITE_BUSY)", 275}, false},

		// Not a coded error at all.
		{"plain error", errors.New("database is locked (5) (SQLITE_BUSY)"), false},
		{"sql.ErrNoRows", sql.ErrNoRows, false},
		{"ErrNotFound", ErrNotFound, false},
		{"nil", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := IsContended(c.err); got != c.want {
				t.Errorf("IsContended(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// TestIsContendedOnRealDriverErrors checks the stand-in above did not let the
// table drift from the driver's actual behaviour: both cases here are real
// errors from modernc.org/sqlite.
//
// Both are produced independently of the store's own DSN, so this test behaves
// identically before and after the fix — it does not rely on the defect being
// present, which is what a harness-produced BUSY would have done.
func TestIsContendedOnRealDriverErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "real.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	ctx := context.Background()
	if _, err := st.CreateTask(ctx, "real errors", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	t.Run("real SQLITE_BUSY is contention", func(t *testing.T) {
		// One raw handle holds the write lock; a second with busy_timeout(0)
		// asks for it and is refused at once. Raw handles with their own DSN,
		// so the store's transaction mode is not involved.
		dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)"
		holder, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatalf("open holder: %v", err)
		}
		t.Cleanup(func() { holder.Close() })
		blocked, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatalf("open blocked: %v", err)
		}
		t.Cleanup(func() { blocked.Close() })

		hc, err := holder.Conn(ctx)
		if err != nil {
			t.Fatalf("holder conn: %v", err)
		}
		t.Cleanup(func() { hc.Close() })
		if _, err := hc.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatalf("holder BEGIN IMMEDIATE: %v", err)
		}
		defer hc.ExecContext(ctx, "ROLLBACK")
		if _, err := hc.ExecContext(ctx,
			`INSERT INTO tasks (subject, brief, name) VALUES ('holder', '', '')`); err != nil {
			t.Fatalf("holder insert: %v", err)
		}

		bc, err := blocked.Conn(ctx)
		if err != nil {
			t.Fatalf("blocked conn: %v", err)
		}
		t.Cleanup(func() { bc.Close() })
		_, err = bc.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil {
			t.Fatal("expected the second BEGIN IMMEDIATE to be refused")
		}
		if !IsContended(err) {
			t.Errorf("IsContended(%v) = false on a real lock conflict, want true", err)
		}
	})

	t.Run("real CHECK violation is not contention", func(t *testing.T) {
		// An extended code with a high byte set (275), so it also proves the
		// masking does not over-match: 275 & 0xFF == 19, not 5.
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatalf("open raw: %v", err)
		}
		t.Cleanup(func() { db.Close() })
		_, err = db.ExecContext(ctx,
			`INSERT INTO findings (task_id, round, seat, title, narrative, citation, class)
			 VALUES (1, 0, 'security', 't', 'n', 'c', 'not-a-valid-class')`)
		if err == nil {
			t.Fatal("expected the class CHECK constraint to refuse this insert")
		}
		if IsContended(err) {
			t.Errorf("IsContended(%v) = true on a CHECK violation, want false — "+
				"a constraint bug must stay a db-error, not become a retry hint", err)
		}
	})
}
