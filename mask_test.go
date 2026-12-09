package larabug

import (
	"reflect"
	"testing"
)

func TestMatchesLikeThePHPSDK(t *testing.T) {
	cases := []struct {
		pattern, text string
		want          bool
	}{
		{"*password*", "password", true},
		{"*password*", "password_confirmation", true},
		{"*password*", "current_password", true},
		{"cardtoken", "cardtoken", true},
		{"cardtoken", "cardtoken2", false},
		{"*password*", "pass", false},
		{"a*b*c", "a-x-b-y-c", true},
		{"a*b*c", "a-x-c-y-b", false},
	}
	for _, c := range cases {
		if got := wildcardMatch(c.pattern, c.text); got != c.want {
			t.Errorf("%q against %q: %v", c.pattern, c.text, got)
		}
	}
}

func TestFindsSecretKeysWhateverTheirCase(t *testing.T) {
	for _, key := range []string{"Authorization", "Cookie", "set-cookie", "X-CSRF-TOKEN", "x-api-key", "api_secret", "PASSWORD", "cardToken", "email"} {
		if !isSecretKey(key) {
			t.Errorf("%s should be masked", key)
		}
	}
	for _, key := range []string{"accept", "user-agent", "tenant", "order_id", "x-request-id"} {
		if isSecretKey(key) {
			t.Errorf("%s should not be masked", key)
		}
	}
}

func TestMasksAtAnyDepth(t *testing.T) {
	got := maskValue(map[string]any{
		"tenant":  "acme",
		"headers": map[string]any{"authorization": "Bearer abc", "accept": "text/html"},
		"form":    []any{map[string]any{"password": "hunter2", "amount": float64(5)}},
		"user":    map[string]any{"token": map[string]any{"nested": "still a secret"}},
	})
	want := map[string]any{
		"tenant":  "acme",
		"headers": map[string]any{"authorization": "***", "accept": "text/html"},
		"form":    []any{map[string]any{"password": "***", "amount": float64(5)}},
		"user":    map[string]any{"token": "***"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestMasksSecretQueryParameters(t *testing.T) {
	cases := map[string]string{
		"https://shop.test/reset?token=abc123&page=2":         "https://shop.test/reset?token=***&page=2",
		"/download?expires=1796213355&signature=a353972d#top": "/download?expires=1796213355&signature=***#top",
		"/orders?page=2&flag":                                 "/orders?page=2&flag",
		"/orders":                                             "/orders",
	}
	for url, want := range cases {
		if got := maskQuery(url); got != want {
			t.Errorf("%s: %s", url, got)
		}
	}
}

func TestMasksSecretRouteParameters(t *testing.T) {
	cases := [][3]string{
		{"/reset-password/8f2c", "/reset-password/{token}", "/reset-password/***"},
		{"/orders/42/ship", "/orders/{order}/ship", "/orders/42/ship"},
		{"/a/b/c", "/a/{token}", "/a/b/c"},
	}
	for _, c := range cases {
		if got := maskRouteParameters(c[0], c[1]); got != c[2] {
			t.Errorf("%s with %s: %s", c[0], c[1], got)
		}
	}
}

func TestMasksPasswordsInURLsAndBearerTokensInText(t *testing.T) {
	cases := map[string]string{
		"can't connect to postgres://app:s3cr3t@db.internal:5432/app (timed out)": "can't connect to postgres://app:***@db.internal:5432/app (timed out)",
		"sent Authorization: Bearer eyJhbGciOi.payload.signature, got 401":        "sent Authorization: Bearer ***, got 401",
		"https://example.com/path?q=1":                                            "https://example.com/path?q=1",
		"redis://cache:6379":                                                      "redis://cache:6379",
		"no urls here ://":                                                        "no urls here ://",
		"ünïcode://ü:ß@höst/ok":                                                   "ünïcode://ü:***@höst/ok",
	}
	for text, want := range cases {
		if got := maskText(text); got != want {
			t.Errorf("%s: %s", text, got)
		}
	}
}

func TestMasksSecretsWrittenAsKeyAndValueInText(t *testing.T) {
	cases := map[string]string{
		"Suite secret leak [go1] password=hunter2 api_key=sk_live_4242": "Suite secret leak [go1] password=*** api_key=***",
		"retry=3 token=abc, page=2":                                     "retry=3 token=***, page=2",
		"a == b and x=1":                                                "a == b and x=1",
		"=leading and trailing=":                                        "=leading and trailing=",
		"pässwörd=ü secret=ß":                                           "pässwörd=ü secret=***",
	}
	for text, want := range cases {
		if got := maskText(text); got != want {
			t.Errorf("%s: %s", text, got)
		}
	}
}
