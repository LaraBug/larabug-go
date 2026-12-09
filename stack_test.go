package larabug

import "testing"

func TestShowsEachFrameWhereItComesFrom(t *testing.T) {
	mods := modules{
		main: "example.com/shop",
		deps: []moduleVersion{{"gopkg.in/yaml.v3", "v3.0.1"}, {"github.com/jackc/pgx/v5", "v5.5.0"}},
	}
	cases := []struct {
		function, path string
		file           string
		inApp          bool
	}{
		{"example.com/shop/orders.(*Service).Hold", "/home/ada/shop/orders/service.go", "orders/service.go", true},
		{"example.com/shop.Run", "/home/ada/shop/run.go", "run.go", true},
		{"main.main", "/home/ada/shop/cmd/server/main.go", "cmd/server/main.go", true},
		{"example.com/shop/orders.Hold.func1", "example.com/shop/orders/hold.go", "orders/hold.go", true},
		{"github.com/jackc/pgx/v5.(*Conn).Query", "/root/go/pkg/mod/github.com/jackc/pgx/v5@v5.5.0/conn.go", "github.com/jackc/pgx/v5@v5.5.0/conn.go", false},
		{"github.com/LaraBug/larabug-go.Report", "/root/go/pkg/mod/github.com/!lara!bug/larabug-go@v0.1.0/capture.go", "github.com/LaraBug/larabug-go@v0.1.0/capture.go", false},
		{"gopkg.in/yaml.v3.unmarshal", "gopkg.in/yaml.v3@v3.0.1/decode.go", "gopkg.in/yaml.v3@v3.0.1/decode.go", false},
		{"github.com/acme/lib.Do", "/home/ada/shop/vendor/github.com/acme/lib/do.go", "github.com/acme/lib/do.go", false},
		{"net/http.HandlerFunc.ServeHTTP", "/usr/local/go/src/net/http/server.go", "net/http/server.go", false},
		{"runtime.goexit", "runtime/asm_amd64.s", "runtime/asm_amd64.s", false},
	}

	for _, c := range cases {
		got := newFrame(mods, c.function, c.path, 10)
		if got.File != c.file || got.InApp != c.inApp {
			t.Errorf("%s: %q %v, want %q %v", c.function, got.File, got.InApp, c.file, c.inApp)
		}
	}

	if got := packageOf(mods, "gopkg.in/yaml.v3.(*decoder).unmarshal"); got != "gopkg.in/yaml.v3" {
		t.Errorf("a module with a dot in its name: %s", got)
	}
	if got := packageOf(mods, "github.com/jackc/pgx/v5/pgconn.(*PgConn).Exec"); got != "github.com/jackc/pgx/v5/pgconn" {
		t.Errorf("a package inside a module: %s", got)
	}
}
