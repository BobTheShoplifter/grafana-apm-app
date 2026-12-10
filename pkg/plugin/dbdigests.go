package plugin

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// MySQL statement digests (performance_schema, through mysqld_exporter) matched to the
// service's own statements, so Top queries can show the database's side of a query: rows
// examined and sent, index use, temporary tables, lock time and errors.
//
// A digest is MySQL's normalized text: literals and value lists replaced by ? and (...),
// identifiers back-quoted, a space around every token ("SELECT `t` . `id` FROM `t` WHERE `id`
// = ?"). The exporter cuts it at --perf_schema.eventsstatements.digest_text_limit characters
// (120 by default). Both sides are reduced to the same token list (sqlTokens) and compared up to
// the cut. A statement is matched only when exactly one digest fits it and no other statement of
// the service fits that digest: with long ORM statements cut at 120 characters several digests
// often share their text, and then nothing is shown rather than another query's numbers.

var (
	reSQLToken = regexp.MustCompile(`[a-z0-9_$@#]+|\?|[^\s\w]`)
	// A value list as a digest writes it, and runs of ? as a normalized statement can leave them.
	reDigestList     = regexp.MustCompile(`\(\s*\.\.\.\s*\)`)
	reDigestEllipsis = regexp.MustCompile(`\?\s*,\s*\.\.\.|\.\.\.`)
)

// sqlTokens reduces a SQL statement or digest text to comparable tokens: lower case, no quotes
// around identifiers, every literal and value list one ?, DISTINCTROW (MySQL's own spelling in
// digests) as DISTINCT, TRUE and FALSE as literals.
func sqlTokens(s string) []string {
	s = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "…"))
	s = strings.ReplaceAll(s, "`", "")
	s = reDigestList.ReplaceAllString(s, "(?)")
	s = reDigestEllipsis.ReplaceAllString(s, "?")
	raw := reSQLToken.FindAllString(s, -1)
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		switch t {
		case "distinctrow":
			t = "distinct"
		case "true", "false":
			t = "?"
		case ";":
			continue
		}
		// Collapse a comma-separated run of ? (an IN or VALUES list) to one.
		if t == "?" && len(out) >= 2 && out[len(out)-1] == "," && out[len(out)-2] == "?" {
			out = out[:len(out)-1]
			continue
		}
		out = append(out, t)
	}
	return out
}

// digestFits reports whether a statement's tokens and a digest's tokens are the same statement,
// each compared only up to where it was cut. A cut side loses its last token, which the cut may
// have split.
func digestFits(stmt []string, stmtCut bool, digest []string, digestCut bool) bool {
	if stmtCut && len(stmt) > 0 {
		stmt = stmt[:len(stmt)-1]
	}
	if digestCut && len(digest) > 0 {
		digest = digest[:len(digest)-1]
	}
	if len(stmt) == 0 || len(digest) == 0 {
		return false
	}
	switch {
	case !stmtCut && !digestCut:
		return tokensEqual(stmt, digest)
	case digestCut && !stmtCut:
		return hasTokenPrefix(stmt, digest)
	case stmtCut && !digestCut:
		return hasTokenPrefix(digest, stmt)
	default:
		if len(stmt) < len(digest) {
			return hasTokenPrefix(digest, stmt)
		}
		return hasTokenPrefix(stmt, digest)
	}
}

func tokensEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hasTokenPrefix(s, prefix []string) bool {
	return len(prefix) <= len(s) && tokensEqual(s[:len(prefix)], prefix)
}

// mysqlDigest is one statement digest of a server in the window (a Postgres statement too:
// pgDigests).
type mysqlDigest struct {
	schema, digest, text string
	calls                float64
	// cut: the exporter cut the text (known for Postgres, whose texts are normalized before
	// matching; MySQL's cut is inferred: digestTextLimit).
	cut bool
}

// digestTextLimit infers the exporter's cut from the digests: the longest text length when more
// than one digest has it (a cut leaves many at exactly the limit). 0 when nothing looks cut.
func digestTextLimit(digests []mysqlDigest) int {
	counts := map[int]int{}
	longest := 0
	for _, d := range digests {
		n := len([]rune(d.text))
		counts[n]++
		longest = max(longest, n)
	}
	if longest > 0 && counts[longest] > 1 {
		return longest
	}
	return 0
}

// digestMatch is the outcome of matching one statement.
type digestMatch struct {
	digest    *mysqlDigest
	ambiguous int // digests (or other statements) competing for it; 0 when matched or none
}

// matchDigests matches each statement (by index) to the one digest that fits it. A digest that
// fits more than one statement belongs to none of them. Pure, for tests.
func matchDigests(statements []string, digests []mysqlDigest) []digestMatch {
	limit := digestTextLimit(digests)
	type tok struct {
		t   []string
		cut bool
	}
	dt := make([]tok, len(digests))
	for i, d := range digests {
		dt[i] = tok{sqlTokens(d.text), d.cut || (limit > 0 && len([]rune(d.text)) >= limit)}
	}
	out := make([]digestMatch, len(statements))
	fitsBy := map[int][]int{} // digest index → statements it fits
	for si, s := range statements {
		st := sqlTokens(s)
		cut := strings.HasSuffix(s, "…")
		var fits []int
		seen := map[string]bool{}
		for di, d := range dt {
			if !digestFits(st, cut, d.t, d.cut) {
				continue
			}
			key := digests[di].schema + "\x00" + digests[di].digest
			if seen[key] {
				continue
			}
			seen[key] = true
			fits = append(fits, di)
		}
		switch len(fits) {
		case 0:
		case 1:
			out[si].digest = &digests[fits[0]]
			fitsBy[fits[0]] = append(fitsBy[fits[0]], si)
		default:
			out[si].ambiguous = len(fits)
		}
	}
	for _, sis := range fitsBy {
		if len(sis) < 2 {
			continue
		}
		for _, si := range sis {
			out[si] = digestMatch{ambiguous: len(sis)}
		}
	}
	return out
}

// digestStats are the server's numbers for one digest over the window.
type digestStats struct {
	calls, seconds, errors, examined, sent, affected, noIndex, tmpDisk, tmp, sortMerge, lock, cpu float64
}

// StatementFlag is a finding about how the database runs a statement.
type StatementFlag struct {
	// Kind: full_scan, examine_ratio, tmp_disk, lock_wait, sort_merge, errors.
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// MySQLStatementStats are the server's numbers for one of the service's statements.
type MySQLStatementStats struct {
	Statement string `json:"statement"`
	DBSystem  string `json:"dbSystem"`
	Schema    string `json:"schema"`
	Digest    string `json:"digest"`
	// Calls is what the server ran in the window (every client of it, not only this service).
	Calls               float64         `json:"calls"`
	AvgLatencyMs        float64         `json:"avgLatencyMs"`
	RowsExaminedPerCall float64         `json:"rowsExaminedPerCall"`
	RowsSentPerCall     float64         `json:"rowsSentPerCall"`
	RowsAffectedPerCall float64         `json:"rowsAffectedPerCall"`
	NoIndexShare        float64         `json:"noIndexShare"`
	TmpDiskTables       float64         `json:"tmpDiskTables"`
	TmpTables           float64         `json:"tmpTables"`
	SortMergePasses     float64         `json:"sortMergePasses"`
	LockTimeMsPerCall   float64         `json:"lockTimeMsPerCall"`
	CPUTimeMsPerCall    float64         `json:"cpuTimeMsPerCall"`
	Errors              float64         `json:"errors"`
	Flags               []StatementFlag `json:"flags,omitempty"`
}

// Thresholds of the statement flags.
const (
	flagNoIndexShare   = 0.5  // at least half the calls scanned without an index
	flagExamineRatio   = 100  // rows examined per row returned
	flagExamineMinRows = 1000 // and at least this many examined per call
	flagTmpDiskShare   = 0.05 // calls that made an on-disk temporary table
	flagLockShare      = 0.2  // lock time against the statement's time
)

// mysqlStatementStats turns a digest's counters into per-call numbers and flags. Pure.
func mysqlStatementStats(stmt, system string, d mysqlDigest, s digestStats) MySQLStatementStats {
	out := MySQLStatementStats{Statement: stmt, DBSystem: system, Schema: d.schema, Digest: d.digest, Calls: roundTo(s.calls, 0)}
	if s.calls <= 0 {
		return out
	}
	per := func(v float64) float64 { return v / s.calls }
	out.AvgLatencyMs = roundTo(per(s.seconds)*1000, 3)
	out.RowsExaminedPerCall = roundTo(per(s.examined), 1)
	out.RowsSentPerCall = roundTo(per(s.sent), 1)
	out.RowsAffectedPerCall = roundTo(per(s.affected), 1)
	out.NoIndexShare = roundTo(math01(per(s.noIndex)), 3)
	out.TmpDiskTables = roundTo(s.tmpDisk, 0)
	out.TmpTables = roundTo(s.tmp, 0)
	out.SortMergePasses = roundTo(s.sortMerge, 0)
	out.LockTimeMsPerCall = roundTo(per(s.lock)*1000, 3)
	out.CPUTimeMsPerCall = roundTo(per(s.cpu)*1000, 3)
	out.Errors = roundTo(s.errors, 0)

	if out.NoIndexShare >= flagNoIndexShare {
		out.Flags = append(out.Flags, StatementFlag{Kind: "full_scan", Text: "Full scan / no index"})
	}
	returned := max(s.sent, s.affected)
	if out.RowsExaminedPerCall >= flagExamineMinRows {
		if returned <= 0 {
			out.Flags = append(out.Flags, StatementFlag{Kind: "examine_ratio",
				Text: "Examines " + fmtThousands(out.RowsExaminedPerCall) + " rows per call and returns none"})
		} else if ratio := s.examined / returned; ratio >= flagExamineRatio {
			out.Flags = append(out.Flags, StatementFlag{Kind: "examine_ratio",
				Text: "Examines " + fmtThousands(ratio) + " rows per row returned"})
		}
	}
	if s.tmpDisk > 0 && s.tmpDisk/s.calls >= flagTmpDiskShare {
		out.Flags = append(out.Flags, StatementFlag{Kind: "tmp_disk", Text: "Temp table on disk"})
	}
	if s.seconds > 0 && s.lock/s.seconds >= flagLockShare {
		out.Flags = append(out.Flags, StatementFlag{Kind: "lock_wait", Text: "Waits on locks"})
	}
	if s.sortMerge > 0 && s.sortMerge/s.calls >= flagTmpDiskShare {
		out.Flags = append(out.Flags, StatementFlag{Kind: "sort_merge", Text: "Sort spills to disk"})
	}
	if s.errors > 0 {
		out.Flags = append(out.Flags, StatementFlag{Kind: "errors", Text: "Errors on the server"})
	}
	return out
}

func math01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// fmtThousands writes a count with thousands separators, no decimals.
func fmtThousands(v float64) string {
	s := strconv.FormatInt(int64(math.Round(v)), 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}
