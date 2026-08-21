package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestRepoPathMigrationBackfillsFromWorktreePath pins task 84's additive
// migration: tasks gains repo_path TEXT NOT NULL with an empty-string default,
// backfilled once from worktree_path.
//
// Why the column has to exist at all: task_start VALIDATES repo_path, composes
// the worktree from it (task_start.go:28-34, :78 → lane.go:28-30) and then
// DISCARDS it — StartLane writes only branch and worktree_path (store.go:352-372)
// — so criterion 2's "what is outstanding on THIS repo?" has no key to group on.
// Deriving the repo back out of worktree_path on every read would be a second,
// inverted copy of lane.go's composition rule, which is the hazard these
// migrations' own comments warn about repeatedly. 0002_lane.sql is the
// precedent: two columns added to a populated tasks table with an empty-string
// default, no rebuild.
//
// Three properties, each a way the backfill can be wrong:
//
//   - the LAST occurrence of ".worktrees" is the split point. A first-match
//     instr() breaks on a repo whose own name contains the literal, and the
//     wrong answer is a repo path that does not exist — silently mis-grouping
//     every finding on that repo.
//   - a task with NO worktree path keeps the empty string. Measured on the live
//     store: 80 of 87 tasks partition cleanly into 8 repos, and the remaining 7
//     have no worktree path at all, so their repo is unknowable by any
//     derivation. Guessing one is worse than admitting it.
//   - nothing else about an existing row changes. It is an ALTER TABLE ADD
//     COLUMN plus an UPDATE, not a rebuild.
func TestRepoPathMigrationBackfillsFromWorktreePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-findings.db")

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}

	// Recreate the schema as production has it just BEFORE this task: the real
	// migration files, in order, stopping before the one that introduces
	// repo_path/findings. Selected by CONTENT rather than by number, so the test
	// does not have to guess which version the implementation picks.
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var files, skipped []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if strings.Contains(string(body), "repo_path") || strings.Contains(string(body), "findings") {
			skipped = append(skipped, e.Name())
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	sort.Strings(skipped)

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

	// Four lanes, three of them derivable and one not.
	seed := []struct {
		subject, status, stage, branch, worktree, wantRepo string
	}{
		{
			subject: "bounded reads", status: "completed", stage: "green",
			branch: "mago/83-bounded-reads", worktree: "/home/dev/Code/mago-mcp.worktrees/83-bounded-reads",
			wantRepo: "/home/dev/Code/mago-mcp",
		},
		{
			// The caveat: the repo's OWN name contains the literal. A first-match
			// instr() cuts at "/home/dev/my" and invents a repo.
			subject: "nested literal", status: "in_progress", stage: "red",
			branch: "mago/12-nested", worktree: "/home/dev/my.worktrees.repo.worktrees/12-nested",
			wantRepo: "/home/dev/my.worktrees.repo",
		},
		{
			subject: "piece storage", status: "in_progress", stage: "green",
			branch: "mago/4-piece-storage", worktree: "/a/b/c/go-torrent.worktrees/4-piece-storage",
			wantRepo: "/a/b/c/go-torrent",
		},
		{
			// One of the 7 live tasks with no worktree path at all.
			subject: "never started", status: "pending", stage: "plan",
			wantRepo: "",
		},
	}
	for _, s := range seed {
		if _, err := db.Exec(
			`INSERT INTO tasks (subject, status, stage, branch, worktree_path) VALUES (?, ?, ?, ?, ?)`,
			s.subject, s.status, s.stage, s.branch, s.worktree); err != nil {
			t.Fatalf("seed %q: %v", s.subject, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	// Open applies the remaining migration(s) — the ones under test.
	st, err := OpenForTest(path)
	if err != nil {
		t.Fatalf("open (migrate) pre-findings db: %v", err)
	}
	defer st.Close()

	if len(skipped) == 0 {
		t.Errorf("no migration introduces tasks.repo_path or the findings table yet (applied all of %v). "+
			"Criterion 2 lists findings ACROSS tasks for a repo, and the repo is not stored anywhere today", files)
	}

	type column struct {
		typ     string
		notNull bool
		dflt    sql.NullString
	}
	cols := map[string]column{}
	rows, err := st.db.Query(`SELECT name, type, "notnull", dflt_value FROM pragma_table_info('tasks')`)
	if err != nil {
		t.Fatalf("pragma_table_info(tasks): %v", err)
	}
	for rows.Next() {
		var name, typ string
		var notNull int
		var dflt sql.NullString
		if err := rows.Scan(&name, &typ, &notNull, &dflt); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols[name] = column{typ, notNull == 1, dflt}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
	col, present := cols["repo_path"]
	if !present {
		names := make([]string, 0, len(cols))
		for n := range cols {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Fatalf("tasks has no repo_path column after migrating (columns: %v). The design's ruling is "+
			"`ALTER TABLE tasks ADD COLUMN repo_path TEXT NOT NULL DEFAULT ''` with a one-time backfill in the "+
			"same migration — 0002_lane.sql is the precedent for adding to a populated tasks with no rebuild", names)
	}
	if !col.notNull {
		t.Errorf("tasks.repo_path is nullable — NOT NULL DEFAULT '' is what makes \"unknown\" one value ('') " +
			"instead of two (NULL and ''), which a WHERE repo_path = ? query would then disagree about")
	}
	if !col.dflt.Valid || strings.Trim(col.dflt.String, "'\"") != "" {
		t.Errorf("tasks.repo_path default = %v, want '' — a populated table needs a default to take the new "+
			"column, and '' is the value the 7 never-started tasks keep", col.dflt)
	}

	for i, s := range seed {
		id := int64(i + 1)
		var repo, subject, status, stage, branch, worktree string
		if err := st.db.QueryRow(
			`SELECT repo_path, subject, status, stage, branch, worktree_path FROM tasks WHERE id = ?`, id,
		).Scan(&repo, &subject, &status, &stage, &branch, &worktree); err != nil {
			t.Fatalf("read back task %d: %v", id, err)
		}
		if repo != s.wantRepo {
			extra := ""
			if strings.Count(s.worktree, ".worktrees") > 1 {
				extra = " — this is the LAST-occurrence caveat: a repo whose own name contains \".worktrees\" " +
					"breaks a first-match instr(), and the invented repo path silently mis-groups every " +
					"finding on it"
			}
			t.Errorf("task %d (%s) repo_path = %q, want %q (from worktree_path %q)%s",
				id, s.subject, repo, s.wantRepo, s.worktree, extra)
		}
		if s.worktree == "" && repo != "" {
			t.Errorf("task %d has no worktree_path but repo_path = %q — a task that never opened a lane has an "+
				"UNKNOWABLE repo (7 of the 87 live tasks), and guessing one is worse than leaving it ''", id, repo)
		}
		if subject != s.subject || status != s.status || stage != s.stage ||
			branch != s.branch || worktree != s.worktree {
			t.Errorf("task %d changed under the migration: got (%q,%q,%q,%q,%q), want (%q,%q,%q,%q,%q) — "+
				"an ADD COLUMN plus an UPDATE of one column must not touch anything else",
				id, subject, status, stage, branch, worktree,
				s.subject, s.status, s.stage, s.branch, s.worktree)
		}
	}

	// The review gate survived: tasks was not rebuilt, so its four triggers are
	// still armed. (0005 is the cautionary precedent — a rebuild silently takes
	// the triggers with it.)
	completed := "completed"
	if _, err := st.UpdateTask(context.Background(), 3, nil, &completed, nil, nil); err == nil {
		t.Error("completing a green, never-shipped task succeeded after the migration — tasks_review_gate is " +
			"gone, which is what a table REBUILD does to triggers; this migration must be ADD COLUMN only")
	}
}

// TestStartLaneWritesRepoPath is the store-level half of the same key, and the
// only place the Go signature is visible at all. StartLane is the ONLY writer of
// tasks.repo_path — the column the cross-task query groups on — and every
// existing call site in this package passes "" for it, so nothing covered the
// write. The tools-layer tests pin the observable path (task_start →
// finding_list(repo_path=…)); this pins the column and the value the reader gets
// back, which is what makes the observable path more than a coincidence.
func TestStartLaneWritesRepoPath(t *testing.T) {
	st, err := OpenForTest(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()

	if _, err := st.CreateTask(ctx, "findings records", "", "", "", ""); err != nil {
		t.Fatalf("create task: %v", err)
	}
	const repo = "/home/dev/Code/mago-mcp"
	task, err := st.StartLane(ctx, 1, "mago/1-findings-records", repo+".worktrees/1-findings-records", repo)
	if err != nil {
		t.Fatalf("start lane: %v", err)
	}
	if task.RepoPath != repo {
		t.Errorf("StartLane returned RepoPath = %q, want %q — the writer's own reply is what task_start emits, so "+
			"a column written but not read back is a key no caller can confirm", task.RepoPath, repo)
	}

	var stored string
	if err := st.db.QueryRowContext(ctx, `SELECT repo_path FROM tasks WHERE id = 1`).Scan(&stored); err != nil {
		t.Fatalf("read back repo_path: %v", err)
	}
	if stored != repo {
		t.Errorf("tasks.repo_path = %q after StartLane, want %q — the repo is discarded again and criterion 2's "+
			"cross-task scope has nothing to group on", stored, repo)
	}
}
