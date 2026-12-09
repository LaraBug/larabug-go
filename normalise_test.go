package larabug

import (
	"strings"
	"testing"
	"time"
)

func TestCollapsesListsAndFoldsWhitespaceLikeThePHPSDK(t *testing.T) {
	cases := map[string]string{
		"SELECT *  FROM users\n WHERE id IN (?, ?, ?)":                       "SELECT * FROM users WHERE id in (...?)",
		"SELECT * FROM users WHERE id IN ($1, $2)":                           "SELECT * FROM users WHERE id in (...?)",
		"INSERT INTO t (a, b) VALUES (?, ?), (?, ?)":                         "INSERT INTO t (a, b) values (...?)",
		"INSERT INTO t (a) VALUES (?)":                                       "INSERT INTO t (a) VALUES (?)",
		"select * from t where id = :id and x = @p1":                         "select * from t where id = :id and x = @p1",
		"select * from t2 where name = 'O''Brien' or 1=1":                    "select * from t2 where name = ? or ?=?",
		"select * from t where a = 'it\\'s' limit 10":                        "select * from t where a = ? limit ?",
		`select "col1", ` + "`2fa`" + ` from t where v > 1.5e3 and h = 0xFF`: `select "col1", ` + "`2fa`" + ` from t where v > ? and h = ?`,
		"select 2fa_codes.id from 2fa_codes":                                 "select 2fa_codes.id from 2fa_codes",
		"update t set a = $12 where b in (1, 2, 3)":                          "update t set a = $12 where b in (...?)",
	}
	for sql, want := range cases {
		if got := normaliseSQL(sql); got != want {
			t.Errorf("%q:\n got %q\nwant %q", sql, got, want)
		}
	}
}

func TestHashesAStatementAsMD5OfTheConnectionAndTheSQL(t *testing.T) {
	// md5("mysql,select 1"), as PHP computes it.
	if got := sqlHash("mysql", "select 1"); got != "6c70948ed55497132a8efc5e7bbe9b36" {
		t.Errorf("hash: %s", got)
	}
	known := statements{}
	first, hash := known.normalise("mysql", "SELECT *\n FROM t WHERE id IN (?, ?)")
	if first != "SELECT * FROM t WHERE id in (...?)" || hash != sqlHash("mysql", first) {
		t.Errorf("normalised: %q %q", first, hash)
	}
	if _, other := known.normalise("sqlite", "SELECT *\n FROM t WHERE id IN (?, ?)"); other == hash {
		t.Error("another connection has the same hash")
	}
}

func TestTemplatesKeysLikeThePHPSDK(t *testing.T) {
	cases := map[string]string{
		"user:8213:profile": "user:{int}:profile",
		"":                  "",
		"settings":          "settings",
		"orders:7":          "orders:{int}",
		"v2:users":          "v2:users",
		"session:550e8400-e29b-41d4-a716-446655440000": "session:{uuid}",
		"mail:ada@example.com:sent":                    "mail:{email}:sent",
		"report:2026-12-08:daily":                      "report:{datetime}:daily",
		"report:2026-12-08T10:00:00Z":                  "report:{datetime}",
		"report:2026/12/08":                            "report:{datetime}",
		"hash:d41d8cd98f00b204e9800998ecf8427e":        "hash:{hash}",
		"job:01ARZ3NDEKTSV4RRFFQ69G5FAV":               "job:{ulid}",
		"s:AbCdEfGhIjKlMnOpQrStUvWxYz0123456789AbCd":   "s:{session}",
		"user8213": "user8213",
		"a-1-b":    "a-{int}-b",
	}
	for key, want := range cases {
		if got := templateKey(key); got != want {
			t.Errorf("%q: %q", key, got)
		}
	}
	if got := templateKey(strings.Repeat("k:", 400)); len([]rune(got)) != 255 {
		t.Errorf("a long key is %d characters", len([]rune(got)))
	}
}

func TestSendsAnOutgoingURLWithoutCredentialsOrQueryValues(t *testing.T) {
	cases := map[string]string{
		"https://user:secret@api.test:8443/users/42/orders?token=abc&page=2#top": "https://api.test:8443/users/{int}/orders?token=&page=",
		"https://api.test/v1/status?key=REDACTED":                                "https://api.test/v1/status?key=",
		"https://api.test": "https://api.test",
	}
	for url, want := range cases {
		if got := outgoingURL(url); got != want {
			t.Errorf("%s: %s", url, got)
		}
	}
	if got := queryKeys("page=2&token=abc"); got != "page,token" {
		t.Errorf("query keys: %s", got)
	}
}

func TestWritesRoutesAsLaraBugStoresThem(t *testing.T) {
	cases := map[string]string{
		"GET /orders/{id}":           "/orders/{id}",
		"/orders/{id}":               "/orders/{id}",
		"POST shop.test/orders/{id}": "/orders/{id}",
		"/files/{path...}":           "/files/{path}",
		"/{$}":                       "/",
		"GET /":                      "/",
		"/orders/{id:[0-9]+}/items":  "/orders/{id}/items",
		"/orders/:id/*rest":          "/orders/{id}/{rest}",
		"":                           "",
	}
	for pattern, want := range cases {
		if got := routePattern(pattern); got != want {
			t.Errorf("%q: %q", pattern, got)
		}
	}
}

func TestFormatsEachStreamsTimes(t *testing.T) {
	at := time.UnixMilli(1_796_400_000_123)
	cases := map[string]string{
		withMilliseconds(at):        "2026-12-04 16:00:00.123",
		plainTime(at):               "2026-12-04 16:00:00",
		iso8601(at):                 "2026-12-04T16:00:00+00:00",
		iso8601WithMilliseconds(at): "2026-12-04T16:00:00.123+00:00",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	if got := milliseconds(12345 * time.Microsecond); got != 12.345 {
		t.Errorf("milliseconds: %v", got)
	}
}

func TestWritesTraceIDsAsTheOtherSDKsDo(t *testing.T) {
	at := time.UnixMilli(1_796_400_000_123)
	id, _ := newTraceID(at)
	if !dashedID.MatchString(id) || !strings.HasPrefix(strings.ReplaceAll(id, "-", ""), "01a241c8ac7b") {
		t.Errorf("id: %s", id)
	}
	other, _ := newTraceID(at)
	if other == id {
		t.Error("two ids are the same")
	}
	if got := parseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"); got != "4bf92f35-77b3-4da6-a3ce-929d0e0e4736" {
		t.Errorf("traceparent: %s", got)
	}
	for _, invalid := range []string{"", "01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "00-00000000000000000000000000000000-00f067aa0ba902b7-01", "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01", "00-xyz-00f067aa0ba902b7-01"} {
		if got := parseTraceparent(invalid); got != "" {
			t.Errorf("%q read as %q", invalid, got)
		}
	}
	if got := parseTraceparent(traceparent(id)); got != id {
		t.Errorf("round trip: %s", got)
	}
}
