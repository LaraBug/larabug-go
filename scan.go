package larabug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// Sending the modules built into the binary to LaraBug, which checks them for
// known vulnerabilities. A Go binary knows its own modules
// (runtime/debug.ReadBuildInfo), so there is nothing to build in: the SDK
// sends them once at start and once a day, from its own goroutine. A small
// file in the temporary directory remembers when LaraBug last answered for
// this list, so a program that cron starts every minute sends it once a day
// too. Only each module's path and version leave the application.

const (
	scanEvery = 24 * time.Hour
	// The most modules LaraBug takes in one scan, and the longest path.
	mostModules     = 20_000
	longestModule   = 214
	modulesLockfile = "go.modules"
)

// modulesList is the binary's modules as text, one per line, path and
// version, the main module first, a module replaced by another as what
// replaced it, and one replaced by a directory by its own path.
type modulesList struct {
	content   string
	goVersion string
	count     int
}

// modulesOf reads the list from a binary's build information.
func modulesOf(info *debug.BuildInfo) modulesList {
	if info == nil {
		return modulesList{}
	}

	var lines []string
	add := func(path, version string) {
		path = strings.TrimSpace(path)
		if path == "" || len(path) > longestModule || strings.ContainsAny(path, " \n") || len(lines) >= mostModules {
			return
		}
		if version == "" {
			version = "(devel)"
		}
		lines = append(lines, path+" "+version)
	}

	add(info.Main.Path, info.Main.Version)
	for _, dep := range info.Deps {
		switch {
		case dep.Replace == nil:
			add(dep.Path, dep.Version)
		case dep.Replace.Version == "":
			// Replaced by a directory on disk: the module's own path, since
			// the directory's says nothing to LaraBug and names a place on
			// the machine that built the binary.
			add(dep.Path, "(devel)")
		default:
			// Replaced by another module, a fork: that module is the code
			// in the binary.
			add(dep.Replace.Path, dep.Replace.Version)
		}
	}

	if len(lines) == 0 {
		return modulesList{goVersion: info.GoVersion}
	}

	return modulesList{content: strings.Join(lines, "\n") + "\n", goVersion: info.GoVersion, count: len(lines)}
}

func (list modulesList) hash() string {
	sum := sha256.Sum256([]byte(list.content))
	return hex.EncodeToString(sum[:])
}

// scanBody is what is posted for a list: a cve_scan with go_modules.
func scanBody(list modulesList, id identity) []byte {
	body, _ := json.Marshal(map[string]any{
		"type":    "cve_scan",
		"project": id.projectKey,
		"go_modules": map[string]any{
			"content_hash": list.hash(),
			"lockfile":     modulesLockfile,
			"content":      list.content,
			"go_version":   truncateRunes(list.goVersion, 50),
			"environment":  truncateRunes(id.environment, 100),
			"source":       "go-sdk",
		},
	})
	return body
}

// scheduledScan is the list the SDK sends by itself.
type scheduledScan struct {
	modules modulesList
	// stamps is the directory where LaraBug's last answers are noted.
	stamps string
	every  time.Duration
}

// scheduledScanFor says what the SDK sends by itself, if anything.
func scheduledScanFor(config Config) *scheduledScan {
	if config.CVEScan == CVEScanOff {
		return nil
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	executable, _ := os.Executable()
	if config.CVEScan == CVEScanAuto && !sendsByItself(info, config.Environment, executable) {
		return nil
	}
	list := modulesOf(info)
	if list.count == 0 {
		return nil
	}
	return &scheduledScan{modules: list, stamps: os.TempDir(), every: scanEvery}
}

// sendsByItself is CVEScanAuto's rule: not in the local environment, not from
// a test binary, and not from a program started with go run, whose binary
// lives in a go-build directory.
func sendsByItself(info *debug.BuildInfo, environment, executable string) bool {
	return environment != "local" &&
		!strings.HasSuffix(info.Path, ".test") &&
		!strings.Contains(filepath.ToSlash(executable), "/go-build")
}

// ScanOutcome is what became of a scan.
type ScanOutcome int

const (
	// ScanNotRunning: the SDK is not running, so nothing was sent.
	ScanNotRunning ScanOutcome = iota
	// ScanNothingToSend: the binary has no build information.
	ScanNothingToSend
	// ScanNotSent: LaraBug asked the SDK to pause a moment ago.
	ScanNotSent
	// ScanQueued: LaraBug stored the list and is checking it.
	ScanQueued
	// ScanUnchanged: LaraBug had the same list less than a day ago.
	ScanUnchanged
	// ScanSkipped: LaraBug skipped it, for the reason given, such as a plan
	// without CVE scanning.
	ScanSkipped
	// ScanAccepted: a success LaraBug did not say more about.
	ScanAccepted
	// ScanRefused: LaraBug refused it, with the status and message given.
	ScanRefused
	// ScanNoAnswer: LaraBug could not be reached, or was too slow.
	ScanNoAnswer
)

// ScanResult is what LaraBug made of a scan.
type ScanResult struct {
	Outcome ScanOutcome
	// Status is the answer's HTTP status, when there was one.
	Status int
	// Reason is why LaraBug skipped it.
	Reason string
	// Message is LaraBug's own explanation, when it gave one.
	Message string
	// Modules is how many modules were sent.
	Modules int
}

// OK reports whether LaraBug took the list or already had it.
func (r ScanResult) OK() bool {
	switch r.Outcome {
	case ScanQueued, ScanUnchanged, ScanAccepted, ScanSkipped:
		return true
	}
	return false
}

// String says what happened, in a sentence.
func (r ScanResult) String() string {
	switch r.Outcome {
	case ScanNotRunning:
		return "LaraBug is not running in this application."
	case ScanNothingToSend:
		return "This binary has no module information to send."
	case ScanNotSent:
		return "The modules were not sent: LaraBug asked the SDK to pause a moment ago. Wait a minute and try again."
	case ScanQueued:
		return "LaraBug is checking them. Vulnerabilities appear in your application's issues."
	case ScanUnchanged:
		return "LaraBug had the same modules less than a day ago, so it skipped these."
	case ScanSkipped:
		if r.Message != "" {
			return r.Message
		}
		return "LaraBug skipped them (" + r.Reason + ")."
	case ScanAccepted:
		return "LaraBug accepted them."
	case ScanRefused:
		explanation := r.Message
		switch {
		case r.Status == 402:
			explanation = "The plan's limit is reached, or the application is deactivated."
		case r.Status == 403 && explanation == "":
			explanation = "CVE scanning is not enabled for this application."
		case r.Status == 422:
			explanation = "LaraBug did not take the payload: " + orDefault(r.Message, "no reason given") + ". A LaraBug that does not know go.modules yet answers this."
		case explanation == "":
			explanation = "See the status for what went wrong."
		}
		return fmt.Sprintf("LaraBug answered with status %d. %s", r.Status, explanation)
	default:
		return "LaraBug did not answer. Check that this machine can reach the address in LB_DSN."
	}
}

func orDefault(text, fallback string) string {
	if text == "" {
		return fallback
	}
	return text
}

// isAnAnswer reports whether LaraBug answered, so asking again before a day
// has passed would get the same answer. A server error or no answer at all
// is worth trying again at the next start.
func (r ScanResult) isAnAnswer() bool {
	switch r.Outcome {
	case ScanQueued, ScanUnchanged, ScanSkipped, ScanAccepted:
		return true
	case ScanRefused:
		return r.Status < 500
	}
	return false
}

// scanResultFrom reads LaraBug's answer: either {"skipped": "plan"} for the
// whole request, or {"scans": {"go": {...}}} with what became of the list.
func scanResultFrom(status int, body []byte) ScanResult {
	var decoded map[string]any
	_ = json.Unmarshal(body, &decoded)

	message := ""
	for _, key := range []string{"message", "error"} {
		if text, ok := decoded[key].(string); ok {
			message = text
			break
		}
	}

	if status < 200 || status >= 300 {
		return ScanResult{Outcome: ScanRefused, Status: status, Message: message}
	}

	answers := []map[string]any{}
	if decoded != nil {
		answers = append(answers, decoded)
	}
	if scans, ok := decoded["scans"].(map[string]any); ok {
		for _, answer := range scans {
			if answer, ok := answer.(map[string]any); ok {
				answers = append(answers, answer)
			}
		}
	}

	for _, answer := range answers {
		if queued, _ := answer["queued"].(bool); queued {
			return ScanResult{Outcome: ScanQueued, Status: status}
		}
	}
	for _, answer := range answers {
		if skipped, ok := answer["skipped"].(string); ok {
			if skipped == "unchanged" {
				return ScanResult{Outcome: ScanUnchanged, Status: status}
			}
			return ScanResult{Outcome: ScanSkipped, Status: status, Reason: skipped, Message: message}
		}
	}
	return ScanResult{Outcome: ScanAccepted, Status: status}
}

// ScanNow sends the modules built into this binary to LaraBug now, whenever
// they were last sent and whatever CVEScan says, and waits up to the
// context's deadline (30 seconds without one) for what LaraBug made of them.
// For a deploy script; the SDK sends them by itself at start and once a day.
func ScanNow(ctx context.Context) ScanResult {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ScanResult{Outcome: ScanNothingToSend}
	}
	return scanModules(ctx, modulesOf(info))
}

// ScanBinary sends the modules built into another Go binary, read from its
// file, as ScanNow does. The larabug command uses it.
func ScanBinary(ctx context.Context, path string) (ScanResult, error) {
	info, err := readBuildInfoFile(path)
	if err != nil {
		return ScanResult{}, err
	}
	return scanModules(ctx, modulesOf(info)), nil
}

func scanModules(ctx context.Context, list modulesList) ScanResult {
	c := current.Load()
	if c == nil {
		return ScanResult{Outcome: ScanNotRunning}
	}
	if list.count == 0 {
		return ScanResult{Outcome: ScanNothingToSend}
	}

	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}

	answer := make(chan ScanResult, 1)
	if !c.errors.send(senderMessage{scanNow: &scanRequest{modules: list, answer: answer}}) {
		return ScanResult{Outcome: ScanNotSent, Modules: list.count}
	}

	select {
	case result := <-answer:
		result.Modules = list.count
		return result
	case <-ctx.Done():
		return ScanResult{Outcome: ScanNoAnswer, Modules: list.count}
	}
}

// scan sends a list and reads the answer. An answer is noted in the list's
// stamp, so the scheduled scans do not ask again for a day.
func (s *errorSender) scan(list modulesList) ScanResult {
	if s.isPaused() {
		return ScanResult{Outcome: ScanNotSent}
	}
	if list.count == 0 {
		return ScanResult{Outcome: ScanNothingToSend}
	}

	got, err := s.poster.post(scanBody(list, s.identity))
	var result ScanResult
	if err != nil {
		result = ScanResult{Outcome: ScanNoAnswer}
	} else {
		s.pauseIfAsked(got)
		result = scanResultFrom(got.status, got.body)
	}

	if result.isAnAnswer() && s.scans != nil {
		writeStamp(stampPath(s.scans.stamps, s.poster.url, s.identity.projectKey, list.hash()), time.Now())
	}

	return result
}

// scheduledScan sends the list unless LaraBug answered for it less than a day
// ago, here or in an earlier run. Whatever happens, the next try is a day from
// now, or when a pause LaraBug asked for ends.
func (s *errorSender) scheduledScan() {
	if s.scans == nil {
		return
	}

	// Set first, so even a bug below cannot make the goroutine try again at
	// once.
	now := time.Now()
	s.nextScan = now.Add(s.scans.every)

	stamp := stampPath(s.scans.stamps, s.poster.url, s.identity.projectKey, s.scans.modules.hash())
	// A stamp from the future, after the clock was set back, is ignored.
	if answeredAt, ok := readStamp(stamp); ok && !answeredAt.After(now) && now.Sub(answeredAt) < s.scans.every {
		s.nextScan = now.Add(s.scans.every - now.Sub(answeredAt))
		return
	}

	result := s.scan(s.scans.modules)
	if result.Outcome == ScanNotSent && s.pausedUntil.After(now) {
		s.nextScan = s.pausedUntil
	}
}

// stampPath is where the SDK notes when LaraBug last answered for this list,
// for this application on this server.
func stampPath(directory, server, projectKey, contentHash string) string {
	sum := sha256.Sum256([]byte(server + "\n" + projectKey + "\n" + contentHash))
	return filepath.Join(directory, "larabug-go-modules-"+hex.EncodeToString(sum[:])[:16])
}

func readStamp(path string) (time.Time, bool) {
	content, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(content)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

// writeStamp notes that LaraBug answered at the given time. Written to a file
// of its own and renamed over the stamp, so a reader never sees half of it
// and a link planted at the stamp's name is replaced, not followed.
func writeStamp(path string, at time.Time) {
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return
	}
	_, err = temporary.WriteString(strconv.FormatInt(at.Unix(), 10))
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temporary.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temporary.Name())
	}
}
