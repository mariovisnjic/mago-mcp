package dashboard

import (
	"regexp"
	"strconv"
	"strings"
)

// rowKind classifies a side-by-side diff row.
type rowKind int

const (
	rowContext rowKind = iota // unchanged: same text both sides
	rowChange                 // a deletion paired with an addition (old | new)
	rowDelete                 // old only
	rowAdd                    // new only
	rowHunk                   // the "@@ ... @@" separator
)

// diffRow is one rendered row of a side-by-side diff. The exported methods are
// what the HTML template calls (text/template can only reach exported members).
type diffRow struct {
	Kind    rowKind
	OldNum  int // 0 = no line on the old side
	NewNum  int // 0 = no line on the new side
	OldText string
	NewText string
	HunkTxt string
}

func (r diffRow) IsHunk() bool  { return r.Kind == rowHunk }
func (r diffRow) ShowOld() bool { return r.Kind == rowContext || r.Kind == rowChange || r.Kind == rowDelete }
func (r diffRow) ShowNew() bool { return r.Kind == rowContext || r.Kind == rowChange || r.Kind == rowAdd }

// Class is the CSS class for the row's <tr>.
func (r diffRow) Class() string {
	switch r.Kind {
	case rowChange:
		return "change"
	case rowDelete:
		return "del"
	case rowAdd:
		return "add"
	case rowHunk:
		return "hunk"
	default:
		return "ctx"
	}
}

// fileDiff is one file's worth of side-by-side rows.
type fileDiff struct {
	Path    string
	Added   int
	Removed int
	Binary  bool
	Rows    []diffRow
}

var hunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseUnifiedDiff turns `git diff` output into per-file side-by-side rows.
// Within a hunk it buffers runs of deletions and additions, then pairs them:
// the i-th deletion sits opposite the i-th addition (a "change" row); leftover
// deletions or additions become one-sided rows. This is the split-diff view.
func parseUnifiedDiff(text string) []fileDiff {
	var files []fileDiff
	var cur *fileDiff
	var oldNum, newNum int
	var oldPath string
	inHunk := false

	type ln struct {
		num  int
		text string
	}
	var dels, adds []ln

	flush := func() {
		if cur == nil {
			return
		}
		i := 0
		for ; i < len(dels) && i < len(adds); i++ {
			cur.Rows = append(cur.Rows, diffRow{Kind: rowChange,
				OldNum: dels[i].num, OldText: dels[i].text,
				NewNum: adds[i].num, NewText: adds[i].text})
		}
		for j := i; j < len(dels); j++ {
			cur.Rows = append(cur.Rows, diffRow{Kind: rowDelete, OldNum: dels[j].num, OldText: dels[j].text})
		}
		for j := i; j < len(adds); j++ {
			cur.Rows = append(cur.Rows, diffRow{Kind: rowAdd, NewNum: adds[j].num, NewText: adds[j].text})
		}
		dels, adds = dels[:0], adds[:0]
	}
	finishFile := func() {
		if cur == nil {
			return
		}
		flush()
		files = append(files, *cur)
		cur = nil
	}

	// Iterate the lines directly rather than through a bufio.Scanner: text is
	// already fully in memory, so a scanner's token cap bounded nothing except
	// how much of it got parsed — one over-cap line (a minified bundle) ended
	// the scan and silently dropped every file after it.
	for raw := range strings.Lines(text) {
		// strings.Lines yields the terminating newline; bufio.ScanLines did not,
		// and also dropped a trailing CR. Match that exactly.
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")

		if strings.HasPrefix(line, "diff --git ") {
			finishFile()
			cur = &fileDiff{}
			inHunk, oldPath = false, ""
			continue
		}
		if cur == nil {
			continue
		}

		if !inHunk {
			switch {
			case strings.HasPrefix(line, "--- "):
				oldPath = cleanDiffPath(strings.TrimPrefix(line, "--- "))
			case strings.HasPrefix(line, "+++ "):
				p := cleanDiffPath(strings.TrimPrefix(line, "+++ "))
				if p == "/dev/null" {
					p = oldPath
				}
				cur.Path = p
			case strings.HasPrefix(line, "rename to "):
				cur.Path = cleanDiffPath(strings.TrimPrefix(line, "rename to "))
			case strings.HasPrefix(line, "Binary files"):
				cur.Binary = true
			case strings.HasPrefix(line, "@@"):
				oldNum, newNum = parseHunkHeader(line)
				cur.Rows = append(cur.Rows, diffRow{Kind: rowHunk, HunkTxt: line})
				inHunk = true
			}
			continue
		}

		// Inside a hunk: every content line is prefixed +, -, or space.
		switch {
		case strings.HasPrefix(line, "@@"):
			flush()
			oldNum, newNum = parseHunkHeader(line)
			cur.Rows = append(cur.Rows, diffRow{Kind: rowHunk, HunkTxt: line})
		case strings.HasPrefix(line, "+"):
			adds = append(adds, ln{num: newNum, text: line[1:]})
			cur.Added++
			newNum++
		case strings.HasPrefix(line, "-"):
			dels = append(dels, ln{num: oldNum, text: line[1:]})
			cur.Removed++
			oldNum++
		case strings.HasPrefix(line, " "):
			flush()
			cur.Rows = append(cur.Rows, diffRow{Kind: rowContext, OldNum: oldNum, NewNum: newNum, OldText: line[1:], NewText: line[1:]})
			oldNum++
			newNum++
		case strings.HasPrefix(line, `\`):
			// "\ No newline at end of file" — ignore
		default:
			inHunk = false // left the hunk region
		}
	}
	finishFile()
	return files
}

func parseHunkHeader(line string) (oldStart, newStart int) {
	m := hunkRe.FindStringSubmatch(line)
	if m == nil {
		return 1, 1
	}
	oldStart, _ = strconv.Atoi(m[1])
	newStart, _ = strconv.Atoi(m[2])
	return oldStart, newStart
}

// cleanDiffPath strips the a/ or b/ prefix git puts on diff paths (leaving
// /dev/null untouched, which marks an added or deleted file).
func cleanDiffPath(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return s
	}
	s = strings.TrimPrefix(s, "a/")
	s = strings.TrimPrefix(s, "b/")
	return s
}
