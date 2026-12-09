package larabug

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Masking secrets before anything leaves the process.
//
// It follows the other SDKs: a value whose name matches one of the patterns
// below (matched without regard to case, `*` standing for anything) becomes
// "***", at any depth. Text is not keys and values, so it gets a narrower
// treatment: the password in a URL, a bearer token, and the value of a secret
// written as key=value are masked, since those are what error messages quote.

const masked = "***"

// The PHP SDK's default blacklist, the headers its request monitoring
// redacts, and the usual names of an API key. The same list as the Rust SDK.
var secretPatterns = []string{
	"*authorization*",
	"*password*",
	"*token*",
	"*auth*",
	"*verification*",
	"*credit_card*",
	"cardtoken",
	"*cvv*",
	"*iban*",
	"*name*",
	"*email*",
	"cookie",
	"set-cookie",
	"x-api-key",
	"*api_key*",
	"*api-key*",
	"*apikey*",
	"*secret*",
	"*card*",
}

// isSecretKey reports whether the value under this name is a secret.
func isSecretKey(key string) bool {
	key = strings.ToLower(key)

	for _, pattern := range secretPatterns {
		if wildcardMatch(pattern, key) {
			return true
		}
	}

	return false
}

// maskValue returns the value with every secret in it replaced, at any depth.
// It works on what encoding/json produces when it decodes into any: maps,
// slices, strings, numbers and booleans. Other values are returned as they
// are, so callers normalise first (see normaliseValue).
func maskValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, inner := range value {
			if isSecretKey(key) {
				out[key] = masked
			} else {
				out[key] = maskValue(inner)
			}
		}
		return out
	case []any:
		out := make([]any, len(value))
		for index, inner := range value {
			out[index] = maskValue(inner)
		}
		return out
	case string:
		return maskText(value)
	default:
		return value
	}
}

// maskText masks the passwords in URLs, bearer tokens and secrets written as
// key=value.
func maskText(text string) string {
	return maskAssignments(maskBearerTokens(maskURLPasswords(text)))
}

// maskAssignments turns password=hunter2 into password=***, for every key
// that is a secret.
func maskAssignments(text string) string {
	if !strings.Contains(text, "=") {
		return text
	}

	isKeyRune := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' }
	endsAValue := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("&,;\"')]}", r) }

	var out strings.Builder
	out.Grow(len(text))
	rest := text

	for {
		equals := strings.IndexByte(rest, '=')
		if equals < 0 {
			break
		}

		before, after := rest[:equals], rest[equals+1:]

		// The key is the run of word characters right before the `=`.
		keyStart := len(before)
		for keyStart > 0 {
			r, size := utf8.DecodeLastRuneInString(before[:keyStart])
			if !isKeyRune(r) {
				break
			}
			keyStart -= size
		}
		key := before[keyStart:]

		out.WriteString(before)
		out.WriteByte('=')

		valueEnd := strings.IndexFunc(after, endsAValue)
		if valueEnd < 0 {
			valueEnd = len(after)
		}

		if key != "" && valueEnd > 0 && isSecretKey(key) {
			out.WriteString(masked)
			rest = after[valueEnd:]
		} else {
			rest = after
		}
	}

	out.WriteString(rest)
	return out.String()
}

// maskQuery masks the values of a URL's secret query parameters, so a reset
// token or a signed URL's signature never leaves the process.
func maskQuery(url string) string {
	before, query, found := strings.Cut(url, "?")
	if !found {
		return url
	}

	query, fragment, hasFragment := strings.Cut(query, "#")

	pairs := strings.Split(query, "&")
	for index, pair := range pairs {
		key, _, isPair := strings.Cut(pair, "=")
		if isPair && (isSecretKey(key) || strings.EqualFold(key, "signature")) {
			pairs[index] = key + "=" + masked
		}
	}

	out := before + "?" + strings.Join(pairs, "&")
	if hasFragment {
		out += "#" + fragment
	}

	return out
}

// maskRouteParameters masks the segments of a path that a route names as a
// secret: with the route /reset-password/{token}, the path
// /reset-password/8f2c becomes /reset-password/***.
func maskRouteParameters(path, route string) string {
	pathSegments := strings.Split(path, "/")
	routeSegments := strings.Split(route, "/")

	// A route that does not line up with the path says nothing about it.
	if len(pathSegments) != len(routeSegments) {
		return path
	}

	for index, pattern := range routeSegments {
		if name, ok := strings.CutPrefix(pattern, "{"); ok {
			if name, ok = strings.CutSuffix(name, "}"); ok && isSecretKey(name) {
				pathSegments[index] = masked
			}
		}
	}

	return strings.Join(pathSegments, "/")
}

// maskURLPasswords turns scheme://user:password@host into scheme://user:***@host.
func maskURLPasswords(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}

	var out strings.Builder
	out.Grow(len(text))
	rest := text

	for {
		start := strings.Index(rest, "://")
		if start < 0 {
			break
		}

		out.WriteString(rest[:start+3])
		afterScheme := rest[start+3:]

		// The part before the host ends at the first `/`, space, or quote.
		authorityEnd := strings.IndexFunc(afterScheme, func(r rune) bool {
			return r == '/' || unicode.IsSpace(r) || r == '"' || r == '\''
		})
		if authorityEnd < 0 {
			authorityEnd = len(afterScheme)
		}
		authority := afterScheme[:authorityEnd]

		at := strings.LastIndexByte(authority, '@')
		colon := -1
		if at >= 0 {
			colon = strings.IndexByte(authority[:at], ':')
		}

		if colon >= 0 {
			out.WriteString(authority[:colon+1])
			out.WriteString(masked)
			out.WriteString(authority[at:])
		} else {
			out.WriteString(authority)
		}

		rest = afterScheme[authorityEnd:]
	}

	out.WriteString(rest)
	return out.String()
}

// maskBearerTokens turns "Bearer abc.def" into "Bearer ***".
func maskBearerTokens(text string) string {
	const bearer = "Bearer "
	if !strings.Contains(text, bearer) {
		return text
	}

	var out strings.Builder
	out.Grow(len(text))
	rest := text

	for {
		start := strings.Index(rest, bearer)
		if start < 0 {
			break
		}

		out.WriteString(rest[:start+len(bearer)])
		after := rest[start+len(bearer):]

		tokenEnd := strings.IndexFunc(after, func(r rune) bool {
			return unicode.IsSpace(r) || r == '"' || r == '\'' || r == ','
		})
		if tokenEnd < 0 {
			tokenEnd = len(after)
		}
		if tokenEnd > 0 {
			out.WriteString(masked)
		}

		rest = after[tokenEnd:]
	}

	out.WriteString(rest)
	return out.String()
}

// wildcardMatch reports whether text matches pattern, where `*` stands for any
// run of characters, as Laravel's Str::is matches the PHP SDK's patterns.
func wildcardMatch(pattern, text string) bool {
	parts := strings.Split(pattern, "*")

	rest, ok := strings.CutPrefix(text, parts[0])
	if !ok {
		return false
	}
	if len(parts) == 1 {
		// No `*` at all: the whole text has to be the pattern.
		return rest == ""
	}

	middle, last := parts[1:len(parts)-1], parts[len(parts)-1]
	for _, part := range middle {
		position := strings.Index(rest, part)
		if position < 0 {
			return false
		}
		rest = rest[position+len(part):]
	}

	return strings.HasSuffix(rest, last)
}
