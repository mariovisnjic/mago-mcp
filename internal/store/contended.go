package store

import "errors"

// coded is how a SQLite result code arrives: the driver's error type carries the
// raw code and exposes it as Code().
//
// Keyed on the INTERFACE rather than on *sqlite.Error, for two reasons. The
// driver's Error has unexported fields and no constructor, so no test can build
// one — a type assertion would leave IsContended's contract unpinnable except by
// racing a real lock. And matching on behaviour keeps this package's driver
// import blank: nothing here has to name the driver package.
type coded interface{ Code() int }

// IsContended reports whether err is SQLite refusing a lock another connection
// holds — the one database error a retry actually fixes, as opposed to a database
// that is genuinely broken. internal/tools routes on it (dbFail) so a lock
// conflict stops being reported as a db-error.
//
// THE MASK IS LOAD-BEARING. The condition surfaces under more than one result
// code, both observed live: SQLITE_BUSY (5) about 98% of the time and
// SQLITE_BUSY_SNAPSHOT (517) about 1.8%. They are the same condition — SQLite
// masks its own return with db->errMask (0xFF by default), and 517 & 0xFF == 5 —
// but the driver stores the RAW code, so `Code() == 5` would silently miss that
// ~2%, along with every other member of the family (261 SQLITE_BUSY_RECOVERY,
// 773 SQLITE_BUSY_TIMEOUT).
//
// It does not over-match: an extended code from another family keeps its own low
// byte, so SQLITE_CONSTRAINT_CHECK (275 & 0xFF == 19) stays a db-error rather
// than becoming a retry hint, and so does SQLITE_LOCKED (6), a different
// condition with an adjacent name.
func IsContended(err error) bool {
	var c coded
	return errors.As(err, &c) && c.Code()&0xFF == 5
}
