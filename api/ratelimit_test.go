package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestTheRateLimiterRefillsAndForgetsIdleKeys(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	limiter := newRateLimiter(60, 2) // one a second, two at once
	limiter.now = func() time.Time { return now }

	for range 2 {
		ok, _ := limiter.allow("a")
		require.True(t, ok)
	}
	ok, wait := limiter.allow("a")
	require.False(t, ok)
	require.InDelta(t, time.Second, wait, float64(10*time.Millisecond))
	// another key has its own bucket
	ok, _ = limiter.allow("b")
	require.True(t, ok)

	now = now.Add(time.Second)
	ok, _ = limiter.allow("a")
	require.True(t, ok)

	// left alone long enough, the buckets are dropped
	now = now.Add(idleAfter + time.Second)
	_, _ = limiter.allow("c")
	require.Len(t, limiter.buckets, 1)
}

func TestTheSignInRoutesAnswer429PastTheLimit(t *testing.T) {
	server, err := New(testStore, &utils.Config{
		Token:  utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"},
		Server: utils.ServerConfig{RateLimit: true},
	})
	require.NoError(t, err)
	router := server.SetupRouter()

	// a number that has no account: refused as unknown until the limit
	body := map[string]string{"phone_number": "+237600000000", "password": "nope"}
	for range loginBurst {
		require.Equal(t, http.StatusNotFound, send(t, router, http.MethodPost, "", "/v1/users/login", body).Code)
	}
	limited := send(t, router, http.MethodPost, "", "/v1/users/login", body)
	require.Equal(t, http.StatusTooManyRequests, limited.Code)
	require.Equal(t, "RATE_LIMITED", errorCode(t, limited))
	require.NotEmpty(t, limited.Header().Get("Retry-After"))
}

func TestXForwardedForIsBelievedOnlyFromTrustedProxies(t *testing.T) {
	ipOf := func(proxies []string, remote string) string {
		router := gin.New()
		require.NoError(t, router.SetTrustedProxies(proxies))
		var seen string
		router.GET("/", func(c *gin.Context) { seen = c.ClientIP() })
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.RemoteAddr = remote + ":1234"
		request.Header.Set("X-Forwarded-For", "203.0.113.7")
		router.ServeHTTP(httptest.NewRecorder(), request)
		return seen
	}
	private := []string{"172.16.0.0/12"}
	// Caddy, on the Docker network
	require.Equal(t, "203.0.113.7", ipOf(private, "172.18.0.5"))
	// anyone else lies in vain
	require.Equal(t, "198.51.100.9", ipOf(private, "198.51.100.9"))
	require.Equal(t, "172.18.0.5", ipOf(nil, "172.18.0.5"))
}
