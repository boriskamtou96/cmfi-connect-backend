package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
)

// The member's own data kept by the app (Bible marks and notes, reading
// plan, meditations, favourite hymns, fasts, teachings heard…), so that they
// follow the account from one phone to another. The server keeps each item
// (a collection, a key, a JSON value) without reading it, encrypted
// (SYNC_ENCRYPTION_KEY), and never logs it. The latest change of an item
// wins; a deletion is an item whose data is null.

const (
	// items in one push
	maxSyncPush = 500
	// bytes of a push
	maxSyncBody = 4 << 20
	// bytes of an item's JSON (a long note)
	maxSyncData = 64 << 10
	maxSyncKey  = 128
	// items a member keeps, deletions included
	maxSyncItems = 50_000
	// items read at once
	defaultSyncPage = 500
	maxSyncPage     = 1000
)

var syncCollectionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// syncItem: an item as the app sends and reads it. Data null: deleted.
type syncItem struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Data       json.RawMessage `json:"data"`
}

type syncPushRequest struct {
	Items []syncItem `json:"items"`
}

type syncPushResponse struct {
	// the items kept (the others were older than the server's)
	Kept int64 `json:"kept"`
}

type syncPage struct {
	Items []syncItem `json:"items"`
	// where to read on from (the last item's seq, or the one asked)
	Next int64 `json:"next"`
	// more to read after [Next]
	More bool `json:"more"`
}

// syncContext binds an encrypted item to its member and place.
func syncContext(userID int64, collection, key string) []byte {
	return fmt.Appendf(nil, "%d/%s/%s", userID, collection, key)
}

func deletedSyncData(data json.RawMessage) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func syncUnavailableError(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, NewErrorResponse(http.StatusServiceUnavailable,
		"SYNC_UNAVAILABLE", errors.New("synchronisation is not set up on this server")))
}

// params checks an item sent by the app and encrypts it.
func (s *Server) syncParams(userID int64, item syncItem, now time.Time) (db.PushSyncItemParams, error) {
	params := db.PushSyncItemParams{Collection: item.Collection, Key: item.Key, UpdatedAt: item.UpdatedAt}
	switch {
	case !syncCollectionPattern.MatchString(item.Collection):
		return params, fmt.Errorf("collection: a-z, 0-9 and _, 40 at most")
	case item.Key == "" || utf8.RuneCountInString(item.Key) > maxSyncKey || !utf8.ValidString(item.Key):
		return params, fmt.Errorf("key: 1 to %d characters", maxSyncKey)
	case item.UpdatedAt.IsZero():
		return params, fmt.Errorf("updated_at is required")
	case len(item.Data) > maxSyncData:
		return params, fmt.Errorf("data: %d bytes at most", maxSyncData)
	}
	// a phone whose clock is ahead would otherwise win for ever
	if params.UpdatedAt.After(now) {
		params.UpdatedAt = now
	}
	if !deletedSyncData(item.Data) {
		var compact bytes.Buffer
		if err := json.Compact(&compact, item.Data); err != nil {
			return params, fmt.Errorf("data: not JSON")
		}
		params.Data = s.vault.Seal(compact.Bytes(), syncContext(userID, item.Collection, item.Key))
	}
	return params, nil
}

// POST /v1/sync: the changes of a phone. Each item replaces the server's
// only when it was changed later; the others are left (the phone reads the
// server's back with GET).
func (s *Server) pushSync(c *gin.Context) {
	if s.vault == nil {
		syncUnavailableError(c)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSyncBody)
	var req syncPushRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.JSON(http.StatusRequestEntityTooLarge, NewErrorResponse(http.StatusRequestEntityTooLarge,
				"TOO_LARGE", fmt.Errorf("%d bytes at most", maxSyncBody)))
			return
		}
		badRequestError(c, err)
		return
	}
	if len(req.Items) > maxSyncPush {
		badRequestError(c, fmt.Errorf("%d items at most", maxSyncPush))
		return
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	now := time.Now()
	params := make([]db.PushSyncItemParams, len(req.Items))
	for i, item := range req.Items {
		var err error
		if params[i], err = s.syncParams(authUser.ID, item, now); err != nil {
			badRequestError(c, fmt.Errorf("item %d: %w", i, err))
			return
		}
	}
	kept, err := s.store.PushSyncItemsTx(c, authUser.ID, params, maxSyncItems)
	if errors.Is(err, db.ErrSyncFull) {
		conflictError(c, fmt.Errorf("%d items at most", maxSyncItems))
		return
	}
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, syncPushResponse{Kept: kept})
}

// GET /v1/sync?after=<seq>&limit=: the member's items changed after [after]
// (0: all of them), deletions included, in the order of the changes.
func (s *Server) listSync(c *gin.Context) {
	if s.vault == nil {
		syncUnavailableError(c)
		return
	}
	after, err := strconv.ParseInt(c.DefaultQuery("after", "0"), 10, 64)
	if err != nil || after < 0 {
		badRequestError(c, fmt.Errorf("after: a number from 0"))
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(defaultSyncPage)))
	if err != nil || limit < 1 || limit > maxSyncPage {
		badRequestError(c, fmt.Errorf("limit: 1 to %d", maxSyncPage))
		return
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	rows, err := s.store.ListSyncItemsAfter(c, db.ListSyncItemsAfterParams{
		UserID: authUser.ID, Seq: after, Size: int32(limit),
	})
	if err != nil {
		internalServerError(c, err)
		return
	}
	page := syncPage{Items: make([]syncItem, len(rows)), Next: after, More: len(rows) == limit}
	for i, row := range rows {
		item := syncItem{Collection: row.Collection, Key: row.Key, UpdatedAt: row.UpdatedAt, Data: json.RawMessage("null")}
		if row.Data != nil {
			plain, err := s.vault.Open(row.Data, syncContext(authUser.ID, row.Collection, row.Key))
			if err != nil {
				// another key than the one that sealed it
				internalServerError(c, fmt.Errorf("sync item %d: %w", row.Seq, err))
				return
			}
			item.Data = plain
		}
		page.Items[i] = item
		page.Next = row.Seq
	}
	apiResponse(c, http.StatusOK, page)
}
