// Package ztfbooks reads the ZTF Books Partner API
// (https://developers.ztfbooks.com): the published catalogue, kept in the
// memory of the server and brought up to date every hour, as their guide asks
// ("Pagination and syncing"). The key never leaves the server: test keys
// (ztf_test_…) take 20 calls a minute and 2,000 a day, whatever the number of
// members.
package ztfbooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultURL serves both kinds of keys, on the real catalogue.
	DefaultURL = "https://apiv2.ztfbooks.com"
	// Covers: the stable addresses of the covers, without a key.
	Covers = DefaultURL + "/partner/v1/covers/"
)

var errNotFound = errors.New("ztfbooks: not in the catalogue")

// limitedError: too many calls this minute, or today with a test key.
type limitedError struct{ wait time.Duration }

func (e limitedError) Error() string {
	return fmt.Sprintf("ztfbooks: too many calls, wait %s", e.wait)
}

type client struct {
	url  string
	key  string
	http *http.Client

	mu sync.Mutex
	// a refused call still counts in its minute: none leaves before
	pausedUntil time.Time
}

func newClient(address, key string) *client {
	if address == "" {
		address = DefaultURL
	}
	return &client{
		url: strings.TrimSuffix(address, "/") + "/partner/v1",
		key: key,
		http: &http.Client{
			Timeout: 15 * time.Second,
			// Go would send the key along to the host of a redirect
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// get asks for [path] and reads its JSON, 8 MB at most (a page of 100 books
// takes a few hundred KB).
func (c *client) get(ctx context.Context, path string, params url.Values, into any) error {
	c.mu.Lock()
	wait := time.Until(c.pausedUntil)
	c.mu.Unlock()
	if wait > 0 {
		return limitedError{wait}
	}

	address := c.url + path
	if len(params) > 0 {
		address += "?" + params.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-API-Key", c.key)
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	switch response.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(into)
	case http.StatusNotFound:
		return errNotFound
	case http.StatusTooManyRequests:
		seconds, err := strconv.Atoi(response.Header.Get("Retry-After"))
		if err != nil || seconds < 1 {
			seconds = 60
		}
		wait := time.Duration(seconds) * time.Second
		c.mu.Lock()
		c.pausedUntil = time.Now().Add(wait)
		c.mu.Unlock()
		return limitedError{wait}
	default:
		// their code says why (PARTNER_API_KEY_INVALID…); never the key
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&refusal)
		return fmt.Errorf("ztfbooks: %s answered %d %s", path, response.StatusCode, refusal.Code)
	}
}
