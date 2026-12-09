package larabug

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Making a statement, a URL path and a time comparable the way the PHP SDK
// does, so LaraBug groups Go's records as it groups PHP's. Runs on the SDK's
// telemetry goroutine.

// withoutLiterals replaces every literal in a statement with ?: quoted
// strings and numbers. A Go application hands database/sql the statement as
// it wrote it, and one written with its values in it would otherwise send
// them. Placeholders ($1, ?, :name, @p1) and identifiers stay as they are.
func withoutLiterals(sql string) string {
	if !strings.ContainsAny(sql, "'0123456789") {
		return sql
	}

	var out strings.Builder
	out.Grow(len(sql))
	isWord := func(b byte) bool {
		return b == '_' || b == '$' || b == '@' || b == ':' || b == '.' ||
			(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b >= 0x80
	}

	for index := 0; index < len(sql); {
		character := sql[index]

		switch {
		case character == '\'':
			// A quoted string, with '' and \' inside it.
			end := index + 1
			for end < len(sql) {
				if sql[end] == '\\' && end+1 < len(sql) {
					end += 2
					continue
				}
				if sql[end] == '\'' {
					if end+1 < len(sql) && sql[end+1] == '\'' {
						end += 2
						continue
					}
					end++
					break
				}
				end++
			}
			out.WriteByte('?')
			index = end

		case character == '"' || character == '`':
			// A quoted identifier stays.
			end := strings.IndexByte(sql[index+1:], character)
			if end < 0 {
				out.WriteString(sql[index:])
				index = len(sql)
				continue
			}
			out.WriteString(sql[index : index+end+2])
			index += end + 2

		case character >= '0' && character <= '9' && (index == 0 || !isWord(sql[index-1])):
			// The whole word: a number, or a name that starts with a digit.
			end := index
			for end < len(sql) && isWord(sql[end]) && sql[end] != ':' && sql[end] != '$' && sql[end] != '@' {
				end++
			}
			if numberPattern.MatchString(sql[index:end]) {
				out.WriteByte('?')
			} else {
				out.WriteString(sql[index:end])
			}
			index = end

		default:
			out.WriteByte(character)
			index++
		}
	}

	return out.String()
}

var (
	numberPattern = regexp.MustCompile(`^(\d+(\.\d*)?([eE]\d+)?|0[xX][0-9a-fA-F]+)$`)
	inListPattern = regexp.MustCompile(`(?i)\bin\s*\([\d?\s,'"$:]+\)`)
	valuesPattern = regexp.MustCompile(`(?i)\bvalues\s*(\([^()]*\)\s*,\s*)+\([^()]*\)`)
)

// normaliseSQL is the statement in the shape it shares with every other run of
// itself, as the PHP SDK's QueryNormaliser makes it: a list after IN and the
// rows of a multi row VALUES collapse, and whitespace is folded.
func normaliseSQL(sql string) string {
	sql = withoutLiterals(sql)
	lower := strings.ToLower(sql)
	if strings.Contains(lower, "in") {
		sql = inListPattern.ReplaceAllString(sql, "in (...?)")
	}
	if strings.Contains(lower, "values") {
		sql = valuesPattern.ReplaceAllString(sql, "values (...?)")
	}
	return strings.Join(strings.Fields(sql), " ")
}

// sqlHash is what the server groups a statement by: the PHP SDK's
// md5(connection.','.normalised_sql).
func sqlHash(connection, normalised string) string {
	sum := md5.Sum([]byte(connection + "," + normalised))
	return hex.EncodeToString(sum[:])
}

// statements remembers each statement's normal form and hash, since an
// application runs the same few hundred statements over and over. Only the
// telemetry goroutine uses it.
type statements map[[2]string][2]string

func (known statements) normalise(connection, raw string) (string, string) {
	key := [2]string{connection, raw}
	if found, ok := known[key]; ok {
		return found[0], found[1]
	}
	if len(known) >= 2000 {
		clear(known)
	}
	normalised := truncateRunes(normaliseSQL(raw), 4000)
	hash := sqlHash(connection, normalised)
	known[key] = [2]string{normalised, hash}
	return normalised, hash
}

// templateKey is a key or a path with its variable parts replaced, as the PHP
// SDK's CacheKeyTemplate does it: user:8213:profile becomes
// user:{int}:profile, /users/42 becomes /users/{int}.
func templateKey(key string) string {
	if key == "" {
		return ""
	}

	key = truncateRunes(key, 512)
	bytes := []byte(key)
	out := make([]byte, 0, len(bytes))
	atBoundary := true

	for index := 0; index < len(bytes); {
		if atBoundary {
			if placeholder, consumed := templateAt(bytes, index); consumed > 0 {
				out = append(out, placeholder...)
				index += consumed
				atBoundary = false
				continue
			}
		}
		out = append(out, bytes[index])
		atBoundary = isDelimiter(bytes[index])
		index++
	}

	return truncateRunes(string(out), 255)
}

func isDelimiter(b byte) bool {
	return strings.IndexByte(":|/\\.-_,;#@=?&+()[]{}<>\"'` \t\r\n", b) >= 0
}

func endsAtDelimiter(bytes []byte, end int) bool {
	return end == len(bytes) || (end < len(bytes) && isDelimiter(bytes[end]))
}

func digitsAt(bytes []byte, from, count int) bool {
	if from < 0 || from+count > len(bytes) {
		return false
	}
	for _, b := range bytes[from : from+count] {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func templateAt(bytes []byte, index int) (string, int) {
	if end := dateTimeAt(bytes, index); end > 0 {
		return "{datetime}", end - index
	}
	if end := emailAt(bytes, index); end > 0 {
		return "{email}", end - index
	}
	if end := uuidAt(bytes, index); end > 0 {
		return "{uuid}", end - index
	}

	length := 0
	for index+length < len(bytes) && !isDelimiter(bytes[index+length]) {
		length++
	}
	if placeholder := classifySegment(bytes[index : index+length]); placeholder != "" {
		return placeholder, length
	}
	return "", 0
}

func classifySegment(segment []byte) string {
	if len(segment) == 0 {
		return ""
	}
	all := func(test func(byte) bool) bool {
		for _, b := range segment {
			if !test(b) {
				return false
			}
		}
		return true
	}
	isHex := func(b byte) bool { return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') }
	isAlphanumeric := func(b byte) bool { return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

	switch {
	case all(func(b byte) bool { return b >= '0' && b <= '9' }):
		return "{int}"
	case (len(segment) == 32 || len(segment) == 40 || len(segment) == 64) && all(isHex):
		return "{hash}"
	case len(segment) == 26 && all(func(b byte) bool { return strings.IndexByte("0123456789ABCDEFGHJKMNPQRSTVWXYZ", b) >= 0 }):
		return "{ulid}"
	case len(segment) == 40 && all(isAlphanumeric):
		return "{session}"
	}
	return ""
}

// dateTimeAt matches 2026-12-08 or 2026/12/08, with an optional time,
// fraction and zone, and returns where it ends, or 0.
func dateTimeAt(bytes []byte, index int) int {
	if index+10 > len(bytes) {
		return 0
	}
	separator := bytes[index+4]
	if !digitsAt(bytes, index, 4) || (separator != '-' && separator != '/') || !digitsAt(bytes, index+5, 2) ||
		bytes[index+7] != separator || !digitsAt(bytes, index+8, 2) {
		return 0
	}
	end := timeAt(bytes, index+10)
	if !endsAtDelimiter(bytes, end) {
		return 0
	}
	return end
}

func timeAt(bytes []byte, start int) int {
	end := start
	if !(end < len(bytes) && strings.IndexByte("Tt _", bytes[end]) >= 0 && digitsAt(bytes, end+1, 2) &&
		end+3 < len(bytes) && bytes[end+3] == ':' && digitsAt(bytes, end+4, 2)) {
		return start
	}
	end += 6
	if end < len(bytes) && bytes[end] == ':' && end+2 < len(bytes) && digitsAt(bytes, end+1, 2) {
		end += 3
	}
	if end < len(bytes) && bytes[end] == '.' && digitsAt(bytes, end+1, 1) {
		end += 2
		for end < len(bytes) && bytes[end] >= '0' && bytes[end] <= '9' {
			end++
		}
	}
	if end < len(bytes) {
		switch bytes[end] {
		case 'Z', 'z':
			return end + 1
		case '+', '-':
			if digitsAt(bytes, end+1, 2) {
				afterHours := end + 3
				minutesAt := afterHours
				if afterHours < len(bytes) && bytes[afterHours] == ':' {
					minutesAt++
				}
				if digitsAt(bytes, minutesAt, 2) {
					return minutesAt + 2
				}
				return afterHours
			}
		}
	}
	return end
}

func emailAt(bytes []byte, index int) int {
	isLocal := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || strings.IndexByte("._%+-'", b) >= 0
	}
	isDomain := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '.' || b == '-'
	}

	local := 0
	for index+local < len(bytes) && isLocal(bytes[index+local]) {
		local++
	}
	if local == 0 || index+local >= len(bytes) || bytes[index+local] != '@' {
		return 0
	}
	domainStart := index + local + 1
	domainEnd := domainStart
	for domainEnd < len(bytes) && isDomain(bytes[domainEnd]) {
		domainEnd++
	}
	domain := bytes[domainStart:domainEnd]
	lastDot := strings.LastIndexByte(string(domain), '.')
	if lastDot < 0 {
		return 0
	}
	topLevel := domain[lastDot+1:]
	if len(topLevel) < 2 {
		return 0
	}
	for _, b := range topLevel {
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
			return 0
		}
	}
	if !endsAtDelimiter(bytes, domainEnd) {
		return 0
	}
	return domainEnd
}

func uuidAt(bytes []byte, index int) int {
	if index+36 > len(bytes) {
		return 0
	}
	for position, b := range bytes[index : index+36] {
		if position == 8 || position == 13 || position == 18 || position == 23 {
			if b != '-' {
				return 0
			}
		} else if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
			return 0
		}
	}
	if !endsAtDelimiter(bytes, index+36) {
		return 0
	}
	return index + 36
}

// outgoingURL is an outgoing request's URL as the PHP SDK sends it: the
// scheme, host and port, the path templated, and the query's names without
// their values. https://user:secret@api.test/users/42?token=abc becomes
// https://api.test/users/{int}?token=.
func outgoingURL(url string) string {
	scheme, rest, hasScheme := strings.Cut(url, "://")
	if !hasScheme {
		scheme, rest = "", url
	}
	rest, _, _ = strings.Cut(rest, "#")
	beforeQuery, query, hasQuery := strings.Cut(rest, "?")

	authority, path := "", beforeQuery
	if hasScheme {
		if slash := strings.IndexByte(beforeQuery, '/'); slash >= 0 {
			authority, path = beforeQuery[:slash], beforeQuery[slash:]
		} else {
			authority, path = beforeQuery, ""
		}
	}
	// Credentials are never sent.
	host := authority[strings.LastIndexByte(authority, '@')+1:]

	var safe strings.Builder
	if hasScheme {
		safe.WriteString(scheme + "://" + host)
	}
	safe.WriteString(templateKey(path))

	if hasQuery {
		var names []string
		for _, pair := range strings.Split(query, "&") {
			if pair != "" {
				name, _, _ := strings.Cut(pair, "=")
				names = append(names, name+"=")
			}
		}
		if len(names) > 0 {
			safe.WriteString("?" + strings.Join(names, "&"))
		}
	}

	return truncateRunes(safe.String(), 2000)
}

// queryKeys are the names of a query string's parameters, comma separated,
// never their values.
func queryKeys(rawQuery string) string {
	var names []string
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair != "" {
			name, _, _ := strings.Cut(pair, "=")
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

// Times in the formats the PHP SDK sends, which differ per stream. All UTC.

// withMilliseconds is a request's timestamp: 2026-12-08 10:00:00.123.
func withMilliseconds(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000")
}

// plainTime is a command's started_at and a task's ran_at: 2026-12-08 10:00:00.
func plainTime(t time.Time) string {
	return t.UTC().Format(time.DateTime)
}

// iso8601 is the times of a job: 2026-12-08T10:00:00+00:00.
func iso8601(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05") + "+00:00"
}

// iso8601WithMilliseconds is a log line's timestamp: 2026-12-08T10:00:00.123+00:00.
func iso8601WithMilliseconds(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000") + "+00:00"
}

// milliseconds is a duration in milliseconds with three decimals, as the PHP
// SDK rounds them.
func milliseconds(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

// offsetMilliseconds is how long after start a child started, never negative.
func offsetMilliseconds(start, child time.Time) float64 {
	return milliseconds(max(child.Sub(start), 0))
}

// routePattern is a route as LaraBug stores it, from whatever form a router
// writes it in: without a method or host, with a leading slash, and with each
// parameter as {name}. Go 1.22's GET /orders/{id}, chi's /orders/{id:[0-9]+},
// gin's /orders/:id and *path, and {rest...} all become /orders/{id} and
// {path} and {rest}.
func routePattern(pattern string) string {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return ""
	}
	// A method in front.
	if method, rest, ok := strings.Cut(pattern, " "); ok && method == strings.ToUpper(method) && !strings.Contains(method, "/") {
		pattern = strings.TrimSpace(rest)
	}
	// A host in front.
	if !strings.HasPrefix(pattern, "/") {
		if slash := strings.IndexByte(pattern, '/'); slash >= 0 {
			pattern = pattern[slash:]
		} else {
			pattern = "/"
		}
	}

	segments := strings.Split(pattern, "/")
	kept := segments[:0]
	for index, segment := range segments {
		switch {
		case segment == "{$}":
			// Go's mark for the end of the path.
			if index == len(segments)-1 {
				continue
			}
		case strings.HasPrefix(segment, ":") && len(segment) > 1:
			segment = "{" + segment[1:] + "}"
		case strings.HasPrefix(segment, "*") && len(segment) > 1:
			segment = "{" + segment[1:] + "}"
		case strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"):
			name := segment[1 : len(segment)-1]
			name, _, _ = strings.Cut(name, ":")
			name = strings.TrimSuffix(name, "...")
			segment = "{" + name + "}"
		}
		kept = append(kept, segment)
	}

	pattern = strings.Join(kept, "/")
	if pattern == "" {
		pattern = "/"
	}
	return pattern
}

func formatFloat(value float64) string {
	return fmt.Sprintf("%g", value)
}
