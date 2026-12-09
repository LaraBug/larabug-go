package larabug

import (
	"context"
	"sort"
	"strings"
	"time"
)

// Go has no standard cache or mail library for the SDK to hook into, so an
// application (or an adapter, such as the one for go-redis) records them
// itself. They are sent in the shapes the PHP SDK sends, inside the request,
// job or command whose context they were recorded with.

// CacheOperation is what a cache call did, in the PHP SDK's words.
type CacheOperation string

const (
	// CacheHit: a read that found the key.
	CacheHit CacheOperation = "hit"
	// CacheMiss: a read that did not.
	CacheMiss CacheOperation = "miss"
	// CacheWrite: a write, an increment or a decrement.
	CacheWrite CacheOperation = "write"
	// CacheForget: a delete or a flush.
	CacheForget CacheOperation = "forget"
)

// CacheCall is one call to a cache.
type CacheCall struct {
	Operation CacheOperation
	// Key is the key. It is sent as a template, with its ids, hashes, UUIDs,
	// email addresses and dates replaced: user:8213:profile goes as
	// user:{int}:profile.
	Key string
	// Store names the cache, such as "redis".
	Store string
	// TTL is how long a write keeps the value. Zero when it is not a write
	// or keeps it for ever.
	TTL time.Duration
	// Started is when the call started. Now when it is zero.
	Started time.Time
}

// RecordCache records a cache call in the request its context belongs to.
// The request counts its hits and misses, and keeps the calls themselves,
// up to LB_REQUEST_MAX_CACHE_EVENTS, when it is sampled. Outside a request it
// does nothing.
func RecordCache(ctx context.Context, call CacheCall) {
	w := workFrom(ctx)
	if w == nil || w.kind != kindRequest {
		return
	}
	c := current.Load()
	if c == nil || c.telemetry == nil || !c.telemetry.config.Requests {
		return
	}
	if call.Started.IsZero() {
		call.Started = time.Now()
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	switch call.Operation {
	case CacheHit:
		w.cacheHits++
	case CacheMiss:
		w.cacheMisses++
	case CacheWrite, CacheForget:
	default:
		return
	}
	if w.detail && len(w.cache) < c.telemetry.config.RequestMaxCacheEvents {
		w.cache = append(w.cache, call)
	}
}

// Mail is one mail sent, or one that failed to send.
type Mail struct {
	// Mailable says what the mail is, such as "OrderShipped". LaraBug groups
	// mail by it.
	Mailable string
	// Subject is the subject. Secrets in it are masked as in a log message.
	Subject string
	// To, Cc and Bcc are the recipients' addresses. Only how many there are
	// and their domains are sent, never the addresses.
	To, Cc, Bcc []string
	// Queued says the mail was queued to be sent later rather than sent.
	Queued bool
	// Failed says sending it failed.
	Failed bool
	// Duration is how long sending it took.
	Duration time.Duration
	// Started is when sending it started. Now less Duration when it is zero.
	Started time.Time
}

// RecordMail records a mail in the request, job or command its context
// belongs to, up to LB_REQUEST_MAX_MAIL of them. A mail that did not fail
// counts as sent. Outside any of those it does nothing.
func RecordMail(ctx context.Context, mail Mail) {
	w := workFrom(ctx)
	if w == nil || w.kind == kindTask {
		return
	}
	c := current.Load()
	if c == nil || c.telemetry == nil {
		return
	}
	if mail.Started.IsZero() {
		mail.Started = time.Now().Add(-mail.Duration)
	}
	record := mailRecord{
		mailable: mail.Mailable,
		subject:  mail.Subject,
		to:       len(mail.To),
		cc:       len(mail.Cc),
		bcc:      len(mail.Bcc),
		domains:  recipientDomains(mail.To, mail.Cc, mail.Bcc),
		queued:   mail.Queued,
		failed:   mail.Failed,
		duration: mail.Duration,
		started:  mail.Started,
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if !mail.Failed {
		w.mailSent++
	}
	if len(w.mail) < c.telemetry.config.RequestMaxMail {
		w.mail = append(w.mail, record)
	}
}

// mailRecord is a mail as it is kept: counts and domains, no addresses.
type mailRecord struct {
	mailable, subject string
	to, cc, bcc       int
	domains           string
	queued, failed    bool
	duration          time.Duration
	started           time.Time
}

// recipientDomains are the domains of the addresses, each once, sorted, as
// the PHP SDK sends them without LB_REQUEST_CAPTURE_MAIL_RECIPIENTS.
func recipientDomains(lists ...[]string) string {
	seen := map[string]bool{}
	for _, list := range lists {
		for _, address := range list {
			at := strings.LastIndexByte(address, '@')
			if at < 0 {
				continue
			}
			domain := strings.ToLower(strings.TrimRight(strings.TrimSpace(address[at+1:]), ">"))
			if domain != "" {
				seen[domain] = true
			}
		}
	}
	domains := make([]string, 0, len(seen))
	for domain := range seen {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	return truncateRunes(strings.Join(domains, ","), 1000)
}

type cacheJSON struct {
	Op        string  `json:"op"`
	KeyPrefix string  `json:"key_prefix"`
	Store     string  `json:"store"`
	TTL       int64   `json:"ttl"`
	StartMs   float64 `json:"start_ms"`
}

type mailJSON struct {
	Mailable         string  `json:"mailable"`
	Subject          string  `json:"subject"`
	ToCount          int     `json:"to_count"`
	CcCount          int     `json:"cc_count"`
	BccCount         int     `json:"bcc_count"`
	RecipientDomains string  `json:"recipient_domains"`
	Queued           int     `json:"queued"`
	Failed           int     `json:"failed"`
	DurationMs       float64 `json:"duration_ms"`
	StartMs          float64 `json:"start_ms"`
}

func cacheAsJSON(calls []CacheCall, start time.Time) []cacheJSON {
	out := make([]cacheJSON, 0, len(calls))
	for _, call := range calls {
		out = append(out, cacheJSON{
			Op:        string(call.Operation),
			KeyPrefix: templateKey(call.Key),
			Store:     truncateRunes(call.Store, 64),
			TTL:       int64(call.TTL / time.Second),
			StartMs:   offsetMilliseconds(start, call.Started),
		})
	}
	return out
}

func mailAsJSON(mail []mailRecord, start time.Time) []mailJSON {
	out := make([]mailJSON, 0, len(mail))
	for _, m := range mail {
		out = append(out, mailJSON{
			Mailable:         truncateRunes(m.mailable, 255),
			Subject:          truncateRunes(maskText(m.subject), 255),
			ToCount:          m.to,
			CcCount:          m.cc,
			BccCount:         m.bcc,
			RecipientDomains: m.domains,
			Queued:           boolNumber(m.queued),
			Failed:           boolNumber(m.failed),
			DurationMs:       milliseconds(m.duration),
			StartMs:          offsetMilliseconds(start, m.started),
		})
	}
	return out
}
