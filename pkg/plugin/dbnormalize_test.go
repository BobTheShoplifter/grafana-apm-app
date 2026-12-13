package plugin

import (
	"strings"
	"testing"
)

func TestNormalizeStatement_SQL(t *testing.T) {
	tests := []struct {
		name   string
		system string
		in     string
		want   string
	}{
		{
			name:   "strips string literal (PII protection)",
			system: "postgresql",
			in:     "SELECT * FROM users WHERE fnr = '12345678901'",
			want:   "SELECT * FROM users WHERE fnr = ?",
		},
		{
			name:   "strips numeric literal",
			system: "postgresql",
			in:     "SELECT * FROM t WHERE id = 42",
			want:   "SELECT * FROM t WHERE id = ?",
		},
		{
			name:   "collapses IN list arity",
			system: "postgresql",
			in:     "SELECT * FROM t WHERE id IN (1, 2, 3, 4)",
			want:   "SELECT * FROM t WHERE id IN (?)",
		},
		{
			name:   "collapses VALUES list",
			system: "postgresql",
			in:     "INSERT INTO t (a,b,c) VALUES (?, ?, ?)",
			want:   "INSERT INTO t (a,b,c) VALUES (?)",
		},
		{
			name:   "canonicalizes postgres positional binds",
			system: "postgresql",
			in:     "SELECT * FROM t WHERE id = $1 AND name = $2",
			want:   "SELECT * FROM t WHERE id = ? AND name = ?",
		},
		{
			name:   "strips block comment",
			system: "postgresql",
			in:     "/* leading comment */ SELECT 1 FROM dual",
			want:   "SELECT ? FROM dual",
		},
		{
			name:   "strips line comment",
			system: "postgresql",
			in:     "SELECT * FROM t -- inline note\nWHERE id = 5",
			want:   "SELECT * FROM t WHERE id = ?",
		},
		{
			name:   "preserves hibernate table aliases (digits in identifiers)",
			system: "oracle",
			in:     "select fd1_0.id from t_fullmakt fd1_0 where fd1_0.aktor_nr in (?)",
			want:   "select fd1_0.id from t_fullmakt fd1_0 where fd1_0.aktor_nr in (?)",
		},
		{
			name:   "strips hex literal",
			system: "h2",
			in:     "SELECT * FROM t WHERE h = 0xDEADBEEF",
			want:   "SELECT * FROM t WHERE h = ?",
		},
		{
			name:   "unknown system defaults to SQL normalizer",
			system: "other_sql",
			in:     "DELETE FROM t WHERE k = 'secret'",
			want:   "DELETE FROM t WHERE k = ?",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeStatement(tt.system, tt.in); got != tt.want {
				t.Errorf("normalizeStatement()\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

// SQL statements that differ only in IN-list arity must fingerprint identically;
// statements with genuinely different structure must not.
func TestNormalizeStatement_SQLGrouping(t *testing.T) {
	a := normalizeStatement("oracle", "select x from t where id in (?)")
	b := normalizeStatement("oracle", "select x from t where id in (?, ?, ?, ?, ?)")
	if a != b {
		t.Errorf("IN-arity variants should collapse equal:\n a=%q\n b=%q", a, b)
	}
	c := normalizeStatement("oracle", "select x from t where id in (?) and k in (?)")
	if a == c {
		t.Errorf("structurally different queries must not collapse: %q == %q", a, c)
	}
}

// A comment marker inside a string literal is part of the literal, and a quote inside a comment
// is part of the comment: no half literal survives and the statement keeps its shape.
func TestNormalizeStatement_CommentMarkersInsideStrings(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{
			"UPDATE users SET bio = 'Hello -- world', ssn = '123-45-6789' WHERE id = 5",
			"UPDATE users SET bio = ?, ssn = ? WHERE id = ?",
		},
		{
			"SELECT id FROM files WHERE path LIKE 'docs/*' AND owner = 'alice@example.com' /*traceparent='00-abc-def-01'*/",
			"SELECT id FROM files WHERE path LIKE ? AND owner = ?",
		},
		{
			"SELECT a /* it's */ FROM t -- don't\nWHERE b = 'x'",
			"SELECT a FROM t WHERE b = ?",
		},
	}
	for _, tt := range tests {
		got := normalizeStatement("mysql", tt.in)
		if got != tt.want {
			t.Errorf("normalizeStatement(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
		for _, leak := range []string{"Hello", "123-45", "alice", "docs"} {
			if strings.Contains(got, leak) {
				t.Errorf("literal %q leaked into %q", leak, got)
			}
		}
	}
}

func TestNormalizeStatement_KeyValue(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"GET pdl::medFamilie:12345678901", "GET ?"},                                      // raw key dropped (PII)
		{"GET 415be5aa5916dd44f97110bfe7425eaa8ba180e32bf0d0c162e7dd2589ae07dc", "GET ?"}, // hashed key dropped
		{"PING", "PING"},
		{"set mykey myvalue", "SET ?"},
		{"HGET hash field", "HGET ?"},
	}
	for _, tt := range tests {
		if got := normalizeStatement("redis", tt.in); got != tt.want {
			t.Errorf("redis normalize %q: got %q want %q", tt.in, got, tt.want)
		}
	}
	// valkey routes through the same key-value normalizer.
	if got := normalizeStatement("valkey", "GET secret-key"); got != "GET ?" {
		t.Errorf("valkey normalize: got %q", got)
	}
}

// Redis keys must never survive normalization — the strongest PII guarantee.
func TestNormalizeStatement_KeyValueDropsArguments(t *testing.T) {
	got := normalizeStatement("redis", "GET user:profile:ola.nordmann@example.com")
	if got != "GET ?" {
		t.Fatalf("redis argument leaked into fingerprint: %q", got)
	}
}

func TestNormalizeStatement_Document(t *testing.T) {
	// $in arity varies per request; must collapse to one fingerprint.
	single := normalizeStatement("mongodb", `{"$match": {"identer": {"$in": ["?"]}}}`)
	many := normalizeStatement("mongodb", `{"$match": {"identer": {"$in": ["?", "?", "?", "?"]}}}`)
	if single != many {
		t.Errorf("mongo $in arity should collapse equal:\n single=%q\n many=%q", single, many)
	}
	// Mongo operators ($match/$project/$in) must be preserved, not stripped.
	if got := single; got != `{"$match": {"identer": {"$in": ["?"]}}}` {
		t.Errorf("mongo operators mangled: %q", got)
	}
	// Bare numeric values are still stripped.
	if got := normalizeStatement("mongodb", `{"find": "t", "limit": 100}`); got != `{"find": "t", "limit": ?}` {
		t.Errorf("mongo number strip: got %q", got)
	}
}

func TestNormalizeStatement_Empty(t *testing.T) {
	if got := normalizeStatement("postgresql", "   "); got != "" {
		t.Errorf("blank statement should normalize to empty, got %q", got)
	}
}

func TestNormalizeStatement_Truncates(t *testing.T) {
	long := "SELECT "
	for i := 0; i < 500; i++ {
		long += "col_x, "
	}
	long += "y FROM t"
	got := normalizeStatement("postgresql", long)
	if len([]rune(got)) > maxStmtOutput+1 { // +1 for the ellipsis rune
		t.Errorf("normalized statement not truncated: len=%d", len([]rune(got)))
	}
}

// MySQL's backslash escape keeps a literal going past \'; a statement cut at maxStmtInput, or a
// literal the grammar cannot close, drops the rest of the statement instead of leaving it raw.
func TestNormalizeStatement_LiteralsThatLeaked(t *testing.T) {
	long := "INSERT INTO notes (body) VALUES ('John Smith " + strings.Repeat("x", maxStmtInput) + "')"
	tests := []struct {
		system, in, want string
	}{
		{"mysql", `UPDATE users SET bio = 'I\'m John Smith, secret' WHERE id = 5`, "UPDATE users SET bio = ? WHERE id = ?"},
		{"mariadb", `SELECT id FROM t WHERE path = 'C:\\' AND owner = 'John Smith'`, "SELECT id FROM t WHERE path = ? AND owner = ?"},
		// MySQL reads "..." as a string literal; backticks quote identifiers.
		{"mysql", "SELECT `name` FROM users WHERE email = \"john@example.com\" AND note = \"say \\\"John Smith\\\"\"", "SELECT `name` FROM users WHERE email = ? AND note = ?"},
		{"mysql", `SELECT a FROM t WHERE b = "John Smith`, "SELECT a FROM t WHERE b = ?"},
		// Postgres reads "..." as an identifier, which stays.
		{"postgresql", `SELECT "userId" FROM "Users" WHERE id = 7`, `SELECT "userId" FROM "Users" WHERE id = ?`},
		{"mysql", long, "INSERT INTO notes (body) VALUES (?"},
		{"postgresql", long, "INSERT INTO notes (body) VALUES (?"},
		// Postgres reads a backslash as itself in a standard literal, and as an escape in E'...'.
		{"postgresql", `SELECT id FROM t WHERE path = 'C:\' AND owner = 'John Smith'`, "SELECT id FROM t WHERE path = ? AND owner = ?"},
		{"postgresql", `UPDATE users SET bio = E'I\'m John Smith' WHERE id = 5`, "UPDATE users SET bio = ? WHERE id = ?"},
		{"postgresql", `SELECT a FROM t WHERE b = 'x' /* John Smith`, "SELECT a FROM t WHERE b = ?"},
		{"postgresql", `SELECT a FROM t WHERE b = 'John Smith`, "SELECT a FROM t WHERE b = ?"},
	}
	for _, tt := range tests {
		got := normalizeStatement(tt.system, tt.in)
		if got != tt.want {
			t.Errorf("%s: normalizeStatement(%.60q)\n got  %q\n want %q", tt.system, tt.in, got, tt.want)
		}
		if strings.Contains(got, "John") || strings.Contains(got, "xxx") {
			t.Errorf("%s: a literal leaked into %q", tt.system, got)
		}
	}
}
