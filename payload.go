package larabug

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
)

// Turning an event into the JSON posted to LaraBug. The shape is the one the
// PHP and Rust SDKs post to /api/log: the keys under "exception" keep their
// PHP names ("exception" is the message, "error" the stack as text,
// "executor" the source around the line). This runs on the SDK's goroutine.

const (
	fileType = "go"
	// The longest class the server stores. A longer one makes it drop the
	// report.
	maxClassLength = 255
	// The longest message the server keeps.
	maxMessageLength = 10_000
	// Lines of source above and below the line that failed, and around each
	// frame. The PHP SDK's defaults.
	executorLines = 12
	frameLines    = 5
	// How many frames carry source.
	maxFramesWithCode = 20
	// The largest body posted. Servers in front of LaraBug commonly refuse
	// a body over a megabyte.
	maxBodySize = 500_000
	// Frames kept when a report is still too large without its source.
	framesKeptWhenTooLarge = 30
	// Source files larger than this are not read.
	maxSourceFileSize = 2 * 1024 * 1024
)

// identity is what every report and record says about the application.
type identity struct {
	projectKey  string
	environment string
	release     string
	host        string
}

type codeLine struct {
	LineNumber int    `json:"line_number"`
	Line       string `json:"line"`
}

type framePayload struct {
	File     string     `json:"file"`
	Line     int        `json:"line"`
	Column   *int       `json:"column"`
	Function string     `json:"function"`
	Class    *string    `json:"class"`
	Type     *string    `json:"type"`
	Code     []codeLine `json:"code"`
	InApp    bool       `json:"in_app"`
}

type exceptionPayload struct {
	Class          string         `json:"class"`
	Exception      string         `json:"exception"`
	Error          string         `json:"error"`
	File           *string        `json:"file"`
	Line           int            `json:"line"`
	Frames         []framePayload `json:"frames"`
	Executor       []codeLine     `json:"executor"`
	FileType       string         `json:"file_type"`
	Environment    string         `json:"environment"`
	Host           string         `json:"host"`
	Method         *string        `json:"method"`
	FullURL        *string        `json:"fullUrl"`
	Release        *string        `json:"release"`
	ProjectVersion *string        `json:"project_version"`
	Storage        map[string]any `json:"storage"`
	CustomData     map[string]any `json:"custom_data"`
	TraceID        *string        `json:"trace_id"`
	ParentTraceID  *string        `json:"parent_trace_id,omitempty"`
	Code           string         `json:"code,omitempty"`
	Fingerprint    string         `json:"fingerprint,omitempty"`
}

type reportPayload struct {
	Project    string           `json:"project"`
	Additional []any            `json:"additional"`
	OccurredAt float64          `json:"occurred_at"`
	Exception  exceptionPayload `json:"exception"`
	User       any              `json:"user"`
}

// buildReport is the body for one event.
func buildReport(e event, id identity) reportPayload {
	sources := sourceFiles{}
	frames := stackFrames(e.pcs)

	file, line := topOfTheStack(frames)
	executor := []codeLine{}
	if file != nil && len(frames) > 0 {
		executor = sources.around(frames[0].Path, frames[0].Line, executorLines)
	}

	var method, url *string
	if e.origin.kind == kindRequest {
		method = optional(e.origin.method)
		url = optional(requestURL(e.origin))
	}

	message := maskText(strings.TrimSpace(e.message))
	if message == "" {
		// The server refuses a report without a message.
		message = e.class
	}

	var user any
	if len(e.user) > 0 {
		user = normaliseValue(map[string]any(e.user))
	}

	return reportPayload{
		Project:    id.projectKey,
		Additional: []any{},
		OccurredAt: float64(e.occurredAt.UnixMicro()) / 1e6,
		Exception: exceptionPayload{
			Class:          truncateRunes(e.class, maxClassLength),
			Exception:      truncateRunes(message, maxMessageLength),
			Error:          traceAsText(frames),
			File:           file,
			Line:           line,
			Frames:         framesAsPayload(frames, &sources),
			Executor:       executor,
			FileType:       fileType,
			Environment:    id.environment,
			Host:           id.host,
			Method:         method,
			FullURL:        url,
			Release:        optional(id.release),
			ProjectVersion: optional(id.release),
			Storage:        storage(e),
			CustomData:     customData(e),
			TraceID:        optional(e.traceID),
			ParentTraceID:  optional(e.parentID),
			Code:           e.code,
			Fingerprint:    e.fingerprint,
		},
		User: user,
	}
}

// encodeReport is the body as JSON, made smaller when it is larger than a
// server takes in one request. What goes first is what costs the most and
// matters the least: the source, then the deep end of the stack, then the
// context values.
func encodeReport(report reportPayload) []byte {
	body, err := json.Marshal(report)
	if err == nil && len(body) <= maxBodySize {
		return body
	}

	report.Exception.Executor = []codeLine{}
	for index := range report.Exception.Frames {
		report.Exception.Frames[index].Code = []codeLine{}
	}
	if body, err = json.Marshal(report); err == nil && len(body) <= maxBodySize {
		return body
	}

	if len(report.Exception.Frames) > framesKeptWhenTooLarge {
		report.Exception.Frames = report.Exception.Frames[:framesKeptWhenTooLarge]
	}
	lines := strings.Split(report.Exception.Error, "\n")
	if len(lines) > framesKeptWhenTooLarge {
		report.Exception.Error = strings.Join(lines[:framesKeptWhenTooLarge], "\n")
	}
	if body, err = json.Marshal(report); err == nil && len(body) <= maxBodySize {
		return body
	}

	custom := map[string]any{}
	for key, value := range report.Exception.CustomData {
		if key != "context" {
			custom[key] = value
		}
	}
	custom["context"] = map[string]any{"_truncated": true}
	report.Exception.CustomData = custom
	report.Exception.Storage = map[string]any{}
	report.User = nil
	body, _ = json.Marshal(report)
	return body
}

// requestURL is the request's URL as it is safe to send, with secret route
// parameters and query parameters masked.
func requestURL(o origin) string {
	if o.path == "" && o.url == "" {
		return ""
	}
	safePath := o.path
	if o.route != "" {
		safePath = maskRouteParameters(o.path, o.route)
	}
	url := o.url
	if url == "" {
		url = safePath
	} else if o.path != "" {
		url = strings.Replace(url, o.path, safePath, 1)
	}
	return maskQuery(url)
}

// topOfTheStack is the file and line the report is about: the application's
// own frame nearest the top of the stack, else the top frame.
func topOfTheStack(frames []frame) (*string, int) {
	for _, f := range frames {
		if f.InApp && f.Line > 0 {
			return optional(f.File), f.Line
		}
	}
	for _, f := range frames {
		if f.Line > 0 {
			return optional(f.File), f.Line
		}
	}
	return nil, 0
}

// traceAsText is the stack in the form PHP prints one, #0 file(line):
// function, which the panel reads when a report has no frames.
func traceAsText(frames []frame) string {
	lines := make([]string, 0, len(frames))
	for index, f := range frames {
		function := f.Function
		if function == "" {
			function = "{unknown}"
		}
		if f.File != "" && f.Line > 0 {
			lines = append(lines, fmt.Sprintf("#%d %s(%d): %s", index, f.File, f.Line, function))
		} else {
			lines = append(lines, fmt.Sprintf("#%d [internal function]: %s", index, function))
		}
	}
	return strings.Join(lines, "\n")
}

func framesAsPayload(frames []frame, sources *sourceFiles) []framePayload {
	payload := make([]framePayload, 0, len(frames))
	withCode := 0

	for _, f := range frames {
		code := []codeLine{}
		if withCode < maxFramesWithCode && f.Path != "" && f.Line > 0 {
			code = sources.around(f.Path, f.Line, frameLines)
			if len(code) > 0 {
				withCode++
			}
		}
		payload = append(payload, framePayload{
			File:     f.File,
			Line:     f.Line,
			Function: f.Function,
			Code:     code,
			InApp:    f.InApp,
		})
	}

	return payload
}

// storage holds facts about the process and, for a request, its headers, in
// the place the PHP SDK puts the server's variables and the headers.
func storage(e event) map[string]any {
	result := map[string]any{
		"RUNTIME": map[string]any{
			"SDK":  "larabug-go/" + Version,
			"GO":   strings.TrimPrefix(runtime.Version(), "go"),
			"OS":   runtime.GOOS,
			"ARCH": runtime.GOARCH,
		},
	}

	if e.origin.kind == kindRequest && len(e.origin.headers) > 0 {
		result["HEADERS"] = maskValue(headersAsMap(e.origin.headers))
	}

	return result
}

// customData says what the error came from, the errors it wraps, and the
// values the application attached, masked.
func customData(e event) map[string]any {
	data := map[string]any{}
	o := e.origin

	switch o.kind {
	case kindRequest:
		path := o.path
		if o.route != "" {
			path = maskRouteParameters(o.path, o.route)
		}
		data["request"] = map[string]any{
			"id":     optional(e.traceID),
			"method": optional(o.method),
			"path":   optional(path),
			"route":  optional(o.route),
			"ip":     optional(o.ip),
		}
	case kindJob:
		data["job"] = map[string]any{
			"id":         optional(o.jobID),
			"name":       optional(o.name),
			"connection": optional(o.connection),
			"queue":      optional(o.queue),
			"attempt":    o.attempt,
		}
	case kindTask:
		data["scheduled_task"] = map[string]any{"name": optional(o.name)}
	case kindCommand:
		data["command"] = map[string]any{"name": optional(o.name)}
	}

	if len(e.causes) > 0 {
		causes := make([]string, len(e.causes))
		for index, cause := range e.causes {
			causes[index] = truncateRunes(maskText(cause), maxMessageLength)
		}
		data["causes"] = causes
	}

	if len(e.values) > 0 || len(e.user) > 0 {
		values := map[string]any{}
		for key, value := range e.values {
			values[key] = value
		}
		// The copy of the user in the context is masked like any value.
		if len(e.user) > 0 {
			values["user"] = map[string]any(e.user)
		}
		data["context"] = maskValue(normaliseValue(values))
	}

	return data
}

// headersAsMap is the headers by lowercase name, at most a hundred, each at
// most 2000 characters, several values joined as HTTP reads them.
func headersAsMap(headers map[string][]string) map[string]any {
	result := map[string]any{}
	for name, values := range headers {
		if len(result) >= 100 {
			break
		}
		result[strings.ToLower(name)] = truncateRunes(strings.Join(values, ", "), 2000)
	}
	return result
}

// normaliseValue is a value of the application's in the shape encoding/json
// decodes into any, so it can be masked. A value that cannot be encoded is
// described instead.
func normaliseValue(value any) any {
	switch value.(type) {
	case nil, string, bool, float64, map[string]any, []any:
		if inner, ok := value.(map[string]any); ok {
			out := make(map[string]any, len(inner))
			for key, item := range inner {
				out[key] = normaliseValue(item)
			}
			return out
		}
		if inner, ok := value.([]any); ok {
			out := make([]any, len(inner))
			for index, item := range inner {
				out[index] = normaliseValue(item)
			}
			return out
		}
		return value
	}

	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return string(encoded)
	}
	return decoded
}

func optional(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// sourceFiles reads each source file at most once per report.
type sourceFiles map[string][]string

// around is the lines around line, or none when the file cannot be read. In a
// deployed application the source is usually not there.
func (files sourceFiles) around(path string, line, linesAround int) []codeLine {
	lines, read := files[path]
	if !read {
		lines = readLines(path)
		files[path] = lines
	}
	if lines == nil {
		return []codeLine{}
	}

	code := []codeLine{}
	for number := max(line-linesAround, 1); number <= line+linesAround; number++ {
		if number-1 >= len(lines) {
			break
		}
		// Each line ends with a newline, which is how the panel joins them.
		code = append(code, codeLine{LineNumber: number, Line: lines[number-1] + "\n"})
	}
	return code
}

func readLines(path string) []string {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxSourceFileSize || !strings.HasSuffix(path, ".go") {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()

	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), maxSourceFileSize)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

// jsonText is a value as JSON.
func jsonText(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
