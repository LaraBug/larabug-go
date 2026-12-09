package larabug

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Version is the SDK's version, sent with every post.
const Version = "0.1.0"

// client is the SDK once Init has started it.
type client struct {
	config    Config
	dsn       DSN
	identity  identity
	poster    *poster
	errors    *errorSender
	telemetry *telemetrySender
}

var (
	current atomic.Pointer[client]
	// startMu keeps two Inits, or an Init and a Close, from overlapping.
	startMu sync.Mutex
	// state says why the SDK is not running, for the test report.
	state atomic.Value // of notRunning
)

type notRunning struct {
	reason      NotRunningReason
	environment string
	allowed     []string
}

// ErrInvalidDSN is returned by Init when LB_DSN, or the DSN set in code, is
// set but cannot be read. errors.Is also matches the ErrDSN errors.
var ErrInvalidDSN = errors.New("larabug: the DSN is not valid, so nothing is reported")

// Init starts the SDK: the goroutines that send error reports and telemetry,
// and the scan of the modules built into the binary. The configuration is
// read from the environment, and each function passed in may change it
// before anything starts.
//
// Without a DSN, or in an environment outside LB_ENVIRONMENTS, nothing starts
// and Init returns nil: an application without LaraBug configured runs as it
// did. An invalid DSN returns an error wrapping ErrInvalidDSN, which never
// quotes the DSN. A second Init changes nothing until Close.
//
// Call Close before the program exits, so what is queued goes out.
func Init(configure ...func(*Config)) error {
	config := configFromEnv(os.LookupEnv)
	for _, change := range configure {
		if change != nil {
			change(&config)
		}
	}

	return start(config.normalised())
}

func start(config Config) error {
	startMu.Lock()
	defer startMu.Unlock()

	if current.Load() != nil {
		return nil
	}

	if config.DSN == "" {
		state.Store(notRunning{reason: ReasonNoDSN})
		return nil
	}

	dsn, err := ParseDSN(config.DSN)
	if err != nil {
		state.Store(notRunning{reason: ReasonInvalidDSN})
		return errors.Join(ErrInvalidDSN, err)
	}

	if !config.reportsIn() {
		state.Store(notRunning{reason: ReasonEnvironment, environment: config.Environment, allowed: config.Environments})
		return nil
	}

	if config.Host == "" {
		config.Host = hostName()
	}

	c := &client{
		config: config,
		dsn:    dsn,
		identity: identity{
			projectKey:  dsn.ProjectKey,
			environment: config.Environment,
			release:     config.Release,
			host:        config.Host,
		},
	}
	c.poster = newPoster(dsn, config)
	c.errors = startErrorSender(c.poster, c.identity, config.QueueSize, scheduledScanFor(config))
	if config.Telemetry.Enabled {
		c.telemetry = startTelemetrySender(c.poster, c.identity, config.Telemetry)
	}

	current.Store(c)
	state.Store(notRunning{})

	return nil
}

// Enabled reports whether the SDK is running: Init found a DSN, and the
// environment is one it reports in.
func Enabled() bool {
	return current.Load() != nil
}

// Flush waits until the queued error reports are sent and the telemetry
// waiting for its batch is posted, or until timeout has passed. It reports
// whether everything went out in time. Close calls it; call it yourself
// before a program exits some other way, such as with os.Exit.
func Flush(timeout time.Duration) bool {
	c := current.Load()
	if c == nil {
		return true
	}
	return c.flush(time.Now().Add(timeout))
}

func (c *client) flush(deadline time.Time) bool {
	var wait sync.WaitGroup
	var errorsDone, telemetryDone atomic.Bool
	telemetryDone.Store(true)

	wait.Add(1)
	go func() {
		defer wait.Done()
		errorsDone.Store(c.errors.flush(deadline))
	}()
	if c.telemetry != nil {
		wait.Add(1)
		go func() {
			defer wait.Done()
			telemetryDone.Store(c.telemetry.flush(deadline))
		}()
	}
	wait.Wait()

	return errorsDone.Load() && telemetryDone.Load()
}

// Close sends what is still queued, waiting up to five seconds in all for the
// error reports and the telemetry, and stops the SDK. Init may start it
// again. Defer it in main:
//
//	if err := larabug.Init(); err != nil {
//		log.Print(err)
//	}
//	defer larabug.Close()
func Close() {
	startMu.Lock()
	defer startMu.Unlock()

	c := current.Swap(nil)
	if c == nil {
		return
	}

	c.flush(time.Now().Add(5 * time.Second))
	c.errors.stop()
	if c.telemetry != nil {
		c.telemetry.stop()
	}
}

// sdkHeader names the SDK and the Go it was built with, as every LaraBug SDK
// names itself: larabug-go/0.1.0 go/1.25.4.
func sdkHeader() string {
	goVersion := runtime.Version()
	if index := strings.Index(goVersion, "go"); index >= 0 {
		goVersion = goVersion[index+2:]
	}
	if index := strings.IndexAny(goVersion, " "); index >= 0 {
		goVersion = goVersion[:index]
	}
	return "larabug-go/" + Version + " go/" + goVersion
}
