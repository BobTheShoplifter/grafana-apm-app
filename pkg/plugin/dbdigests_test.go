package plugin

import (
	"strings"
	"testing"
)

func TestSQLTokensMatchDigestText(t *testing.T) {
	cases := []struct{ stmt, digest string }{
		{"SELECT `o`.`id` AS `o_id`, `o`.`total` FROM `orders` `o` WHERE `o`.`id` = ?",
			"SELECT `o` . `id` AS `o_id` , `o` . `total` FROM `orders` `o` WHERE `o` . `id` = ?"},
		{"SELECT DISTINCT `a`.`id` FROM `items` `a` WHERE `a`.`id` IN (?)",
			"SELECT DISTINCTROW `a` . `id` FROM `items` `a` WHERE `a` . `id` IN (...)"},
		{"INSERT INTO `orders`(`id`, `total`) VALUES (?, ?)",
			"INSERT INTO `orders` ( `id` , `total` ) VALUES (...)"},
		{"select id from orders where paid = true limit ?",
			"SELECT `id` FROM `orders` WHERE `paid` = ? LIMIT ?"},
		{"COMMIT", "COMMIT"},
	}
	for _, c := range cases {
		a, b := sqlTokens(c.stmt), sqlTokens(c.digest)
		if !tokensEqual(a, b) {
			t.Errorf("tokens differ:\n %v\n %v", a, b)
		}
	}
}

func TestDigestFits(t *testing.T) {
	full := sqlTokens("SELECT `id` FROM `orders` WHERE `status` = ? AND `customer_id` = ?")
	cut := sqlTokens("SELECT `id` FROM `orders` WHERE `status` = ? AND `custo")
	other := sqlTokens("SELECT `id` FROM `orders` WHERE `status` = ?")
	if !digestFits(full, false, cut, true) {
		t.Error("a cut digest fits the statement it starts")
	}
	if digestFits(full, false, other, false) {
		t.Error("a complete digest must match the whole statement")
	}
	if !digestFits(cut, true, full, false) {
		t.Error("a cut statement fits the digest it starts")
	}
	if digestFits(nil, false, full, false) {
		t.Error("empty statement")
	}
}

func digestsFixture() []mysqlDigest {
	long := func(tail string) string {
		// 120 characters, as the exporter cuts them by default.
		base := "SELECT `Order` . `id` AS `Order_id` , `Order` . `customer_id` AS `Order_customer_id` , `Order` . `total` AS `Order_total` "
		s := base + tail
		return s[:120]
	}
	return []mysqlDigest{
		{schema: "shop", digest: "d1", text: "SELECT `id` FROM `orders` WHERE `status` = ? LIMIT ?", calls: 500},
		{schema: "shop", digest: "d2", text: long("FROM `orders` `Order` WHERE `id` = ?"), calls: 90},
		{schema: "shop", digest: "d3", text: long("FROM `orders` `Order` WHERE `customer_id` = ?"), calls: 80},
		{schema: "shop", digest: "d4", text: "COMMIT", calls: 9000},
		{schema: "shop", digest: "d5", text: strings.Repeat("x", 120), calls: 1},
	}
}

func TestMatchDigests(t *testing.T) {
	stmts := []string{
		"SELECT `id` FROM `orders` WHERE `status` = ? LIMIT ?",
		// Two ORM statements that share their first 120 characters: both digests fit both.
		"SELECT `Order`.`id` AS `Order_id`, `Order`.`customer_id` AS `Order_customer_id`, `Order`.`total` AS `Order_total` FROM `orders` `Order` WHERE `id` = ?",
		"COMMIT",
		"SELECT `id` FROM `items` WHERE `sku` = ?",
	}
	got := matchDigests(stmts, digestsFixture())
	if got[0].digest == nil || got[0].digest.digest != "d1" {
		t.Errorf("exact match: %+v", got[0])
	}
	if got[1].digest != nil || got[1].ambiguous != 2 {
		t.Errorf("two cut digests fit: must be ambiguous, got %+v", got[1])
	}
	if got[2].digest == nil || got[2].digest.digest != "d4" {
		t.Errorf("COMMIT: %+v", got[2])
	}
	if got[3].digest != nil || got[3].ambiguous != 0 {
		t.Errorf("no digest: %+v", got[3])
	}
	// A digest that fits two of the service's statements belongs to neither.
	dup := matchDigests([]string{"COMMIT", "commit"}, digestsFixture())
	if dup[0].digest != nil || dup[1].digest != nil || dup[0].ambiguous != 2 {
		t.Errorf("shared digest: %+v", dup)
	}
	if limit := digestTextLimit(digestsFixture()); limit != 120 {
		t.Errorf("limit = %d", limit)
	}
	if limit := digestTextLimit(digestsFixture()[:1]); limit != 0 {
		t.Errorf("nothing cut: limit = %d", limit)
	}
}

func TestMySQLStatementStatsFlags(t *testing.T) {
	d := mysqlDigest{schema: "shop", digest: "d1"}
	s := mysqlStatementStats("SELECT ...", "mysql", d, digestStats{
		calls: 100, seconds: 2, examined: 500_000, sent: 100, noIndex: 90, tmpDisk: 20, tmp: 20, lock: 1, errors: 3, sortMerge: 10,
	})
	if s.RowsExaminedPerCall != 5000 || s.RowsSentPerCall != 1 || s.NoIndexShare != 0.9 || s.AvgLatencyMs != 20 || s.LockTimeMsPerCall != 10 {
		t.Errorf("per call: %+v", s)
	}
	kinds := map[string]string{}
	for _, f := range s.Flags {
		kinds[f.Kind] = f.Text
	}
	for _, k := range []string{"full_scan", "examine_ratio", "tmp_disk", "lock_wait", "sort_merge", "errors"} {
		if kinds[k] == "" {
			t.Errorf("missing flag %s in %+v", k, s.Flags)
		}
	}
	if kinds["examine_ratio"] != "Examines 5,000 rows per row returned" {
		t.Errorf("ratio text: %q", kinds["examine_ratio"])
	}
	quiet := mysqlStatementStats("SELECT ...", "mysql", d, digestStats{calls: 100, seconds: 0.1, examined: 100, sent: 100})
	if len(quiet.Flags) != 0 {
		t.Errorf("a cheap indexed query has no flags: %+v", quiet.Flags)
	}
	none := mysqlStatementStats("DELETE ...", "mysql", d, digestStats{calls: 10, examined: 20_000})
	if len(none.Flags) != 1 || !strings.Contains(none.Flags[0].Text, "returns none") {
		t.Errorf("examines and returns nothing: %+v", none.Flags)
	}
	if zero := mysqlStatementStats("x", "mysql", d, digestStats{}); zero.AvgLatencyMs != 0 || len(zero.Flags) != 0 {
		t.Errorf("no calls: %+v", zero)
	}
}

func TestFmtThousands(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 999: "999", 1000: "1,000", 1234567.4: "1,234,567"} {
		if got := fmtThousands(in); got != want {
			t.Errorf("fmtThousands(%v) = %q, want %q", in, got, want)
		}
	}
}
