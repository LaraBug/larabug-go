package larabug

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseDSN(t *testing.T) {
	dsn, err := ParseDSN("  https://login-key:project-key@www.larabug.com/api/log\n")
	if err != nil {
		t.Fatalf("expected the DSN to parse, got %v", err)
	}

	if dsn.LoginKey != "login-key" || dsn.ProjectKey != "project-key" {
		t.Fatalf("unexpected keys: %q and %q", dsn.LoginKey, dsn.ProjectKey)
	}
	if dsn.Endpoint != "https://www.larabug.com/api/log" {
		t.Fatalf("unexpected endpoint: %q", dsn.Endpoint)
	}
}

func TestParseDSNKeepsThePort(t *testing.T) {
	dsn, err := ParseDSN("http://login-key:project-key@127.0.0.1:8765/api/log")
	if err != nil {
		t.Fatalf("expected the DSN to parse, got %v", err)
	}
	if dsn.Endpoint != "http://127.0.0.1:8765/api/log" {
		t.Fatalf("unexpected endpoint: %q", dsn.Endpoint)
	}
}

func TestParseDSNRefusals(t *testing.T) {
	cases := map[string]error{
		"":                                   ErrDSNEmpty,
		"   ":                                ErrDSNEmpty,
		"ftp://a:b@www.larabug.com/api/log":  ErrDSNScheme,
		"www.larabug.com/api/log":            ErrDSNScheme,
		"https://a:b@/api/log":               ErrDSNHost,
		"https://www.larabug.com/api/log":    ErrDSNLoginKey,
		"https://:b@www.larabug.com/api/log": ErrDSNLoginKey,
		"https://a@www.larabug.com/api/log":  ErrDSNProjectKey,
		"https://a:@www.larabug.com/api/log": ErrDSNProjectKey,
		"https://a:b@www.larabug.com/%zz":    ErrDSNInvalid,
	}

	for value, want := range cases {
		if _, err := ParseDSN(value); !errors.Is(err, want) {
			t.Errorf("ParseDSN(%q): expected %v, got %v", value, want, err)
		}
	}
}

func TestADSNNeverPrintsItsKeys(t *testing.T) {
	dsn, err := ParseDSN("https://secret-login:secret-project@www.larabug.com/api/log")
	if err != nil {
		t.Fatal(err)
	}

	for _, printed := range []string{fmt.Sprint(dsn), fmt.Sprintf("%v", dsn), fmt.Sprintf("%+v", dsn), fmt.Sprintf("%#v", dsn), fmt.Sprintf("%s", dsn)} {
		if strings.Contains(printed, "secret") {
			t.Errorf("the keys leaked into %q", printed)
		}
	}
}

func TestAnInvalidDSNDoesNotQuoteItself(t *testing.T) {
	_, err := ParseDSN("https://secret-login:secret-project@www.larabug.com/%zz")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected an error without the keys, got %v", err)
	}
}
