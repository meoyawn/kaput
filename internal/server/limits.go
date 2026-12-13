package server

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	limitIdle = 10 * time.Minute

	// Anyone can send a report, so senders are held back one network at a time and all together.
	reportsPerSecond      = 0.5
	reportsBurst          = 30
	reportsTotalPerSecond = 20
	reportsTotalBurst     = 600

	// Guessing a key must stay slow, and so must asking the owner to let a command line in.
	guessPerSecond = 1
	guessBurst     = 30
)

type bucket struct {
	limiter *rate.Limiter
	used    time.Time
}

// limits holds one token bucket per key.
type limits struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

func newLimits() *limits { return &limits{buckets: map[string]*bucket{}} }

func (l *limits) allow(key string, perSecond rate.Limit, burst int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	found, ok := l.buckets[key]
	if !ok {
		found = &bucket{limiter: rate.NewLimiter(perSecond, burst)}
		l.buckets[key] = found
	}
	found.used = time.Now()
	return found.limiter.Allow()
}

// blocked says whether a caller has already spent its bucket, without spending a token.
func (l *limits) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	found, ok := l.buckets[key]
	if !ok {
		return false
	}
	found.used = time.Now()
	return found.limiter.Tokens() < 1
}

func (l *limits) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, each := range l.buckets {
		if time.Since(each.used) > limitIdle {
			delete(l.buckets, key)
		}
	}
}
