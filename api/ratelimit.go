package api

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

// rateLimiter gives each key (an address, a phone number) a bucket of
// [burst] requests refilled at [perMinute]. The buckets left alone for
// [idleAfter] are forgotten, so the memory stays bounded by the keys seen
// lately. One instance of the API: the buckets live in its memory.
type rateLimiter struct {
	limit rate.Limit
	burst int

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
	now       func() time.Time
}

type bucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

const idleAfter = 10 * time.Minute

// The limits, generous: many members share one address (the Wi-Fi of a
// church during a conference, the carriers' NAT).
const (
	// sign-in, sign-up, forgotten password, Google or Apple: per address
	authPerMinute = 60
	authBurst     = 60
	// the pseudo checked while typed, the invitation link: per address
	lookupPerMinute = 120
	lookupBurst     = 60
	// the wrong passwords tried on one number, wherever they come from
	loginPerMinute = 10.0 / 15
	loginBurst     = 10
)

// rateLimits are the buckets of the server, none with RATE_LIMIT=off (and in
// the tests, whose configuration leaves it unset).
type rateLimits struct {
	auth   *rateLimiter
	lookup *rateLimiter
	login  *rateLimiter
}

func newRateLimits(on bool) rateLimits {
	if !on {
		return rateLimits{}
	}
	return rateLimits{
		auth:   newRateLimiter(authPerMinute, authBurst),
		lookup: newRateLimiter(lookupPerMinute, lookupBurst),
		login:  newRateLimiter(loginPerMinute, loginBurst),
	}
}

func newRateLimiter(perMinute float64, burst int) *rateLimiter {
	return &rateLimiter{
		limit:   rate.Limit(perMinute / 60),
		burst:   burst,
		buckets: map[string]*bucket{},
		now:     time.Now,
	}
}

// allow takes a request from [key]'s bucket; when it is empty, it says how
// long to wait before the next one.
func (l *rateLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if now.Sub(l.lastSweep) > idleAfter {
		for k, b := range l.buckets {
			if now.Sub(b.lastSeen) > idleAfter {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{limiter: rate.NewLimiter(l.limit, l.burst)}
		l.buckets[key] = b
	}
	b.lastSeen = now
	reservation := b.limiter.ReserveN(now, 1)
	if delay := reservation.DelayFrom(now); delay > 0 {
		reservation.CancelAt(now)
		return false, delay
	}
	return true, 0
}

// limitByIP slows down the requests of one address (c.ClientIP: the one Caddy
// saw, see TRUSTED_PROXIES). A nil limiter lets everything through.
func limitByIP(l *rateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if l != nil {
			if ok, wait := l.allow(c.ClientIP()); !ok {
				tooManyRequests(c, wait)
				return
			}
		}
		c.Next()
	}
}

// tooManyRequests: 429 RATE_LIMITED, with the seconds to wait in Retry-After.
func tooManyRequests(c *gin.Context, wait time.Duration) {
	c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, NewErrorResponse(
		http.StatusTooManyRequests, "RATE_LIMITED", errTooManyRequests,
	))
}

var errTooManyRequests = errors.New("too many requests, try again later")
