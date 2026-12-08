package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/stretchr/testify/require"
)

func newSyncTestRouter(t *testing.T) http.Handler {
	server, err := New(testStore, &utils.Config{
		Token: utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"},
		Sync:  utils.SyncConfig{EncryptionKey: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32)))},
	})
	require.NoError(t, err)
	return server.SetupRouter()
}

func syncItemOf(collection, key string, at time.Time, data any) map[string]any {
	return map[string]any{"collection": collection, "key": key, "updated_at": at, "data": data}
}

func pushSyncItems(t *testing.T, router http.Handler, token string, items ...map[string]any) syncPushResponse {
	response := send(t, router, http.MethodPost, token, "/v1/sync", map[string]any{"items": items})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[syncPushResponse](t, response)
}

func readSync(t *testing.T, router http.Handler, token string, after int64) syncPage {
	response := send(t, router, http.MethodGet, token, fmt.Sprintf("/v1/sync?after=%d", after), nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[syncPage](t, response)
}

func TestSyncKeepsTheLatestChangeOfEachItem(t *testing.T) {
	router := newSyncTestRouter(t)
	grace := registerMember(t, router, nil)
	monday := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	// the first phone sends two marks and a note
	require.Equal(t, int64(3), pushSyncItems(t, router, grace.Token,
		syncItemOf("bible_marks", "JHN.3.16", monday, map[string]any{"color": 1}),
		syncItemOf("bible_marks", "ROM.8.28", monday, map[string]any{"bookmarked": true}),
		syncItemOf("bible_notes", "JHN.3.16-18", monday, map[string]any{"text": "Dieu a tant aimé"}),
	).Kept)

	// the second phone reads them all
	all := readSync(t, router, grace.Token, 0)
	require.Len(t, all.Items, 3)
	require.False(t, all.More)
	require.JSONEq(t, `{"color":1}`, string(all.Items[0].Data))

	// it changed the note later, the first phone earlier: the later stays,
	// at the same time the server's
	pushSyncItems(t, router, grace.Token,
		syncItemOf("bible_notes", "JHN.3.16-18", monday.Add(2*time.Hour), map[string]any{"text": "plus tard"}))
	require.Equal(t, int64(0), pushSyncItems(t, router, grace.Token,
		syncItemOf("bible_notes", "JHN.3.16-18", monday.Add(time.Hour), map[string]any{"text": "plus tôt"}),
		syncItemOf("bible_notes", "JHN.3.16-18", monday.Add(2*time.Hour), map[string]any{"text": "en même temps"}),
	).Kept)

	// a deletion travels like a change, and only what changed comes back
	pushSyncItems(t, router, grace.Token, syncItemOf("bible_marks", "ROM.8.28", monday.Add(3*time.Hour), nil))
	changed := readSync(t, router, grace.Token, all.Next)
	require.Len(t, changed.Items, 2)
	require.Equal(t, "JHN.3.16-18", changed.Items[0].Key)
	require.JSONEq(t, `{"text":"plus tard"}`, string(changed.Items[0].Data))
	require.Equal(t, "ROM.8.28", changed.Items[1].Key)
	require.Equal(t, "null", string(changed.Items[1].Data))
	require.Empty(t, readSync(t, router, grace.Token, changed.Next).Items)

	// a clock ahead doesn't win for ever
	pushSyncItems(t, router, grace.Token,
		syncItemOf("bible_bookmark", "current", time.Now().AddDate(1, 0, 0), "MAT.5"))
	pushSyncItems(t, router, grace.Token,
		syncItemOf("bible_bookmark", "current", time.Now().Add(time.Minute), "MAT.6"))
	last := readSync(t, router, grace.Token, changed.Next)
	require.Len(t, last.Items, 1)
	require.JSONEq(t, `"MAT.6"`, string(last.Items[0].Data))
}

func TestSyncedItemsAreTheMembersOwnAndEncrypted(t *testing.T) {
	router := newSyncTestRouter(t)
	grace := registerMember(t, router, nil)
	other := registerMember(t, router, nil)
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	pushSyncItems(t, router, grace.Token,
		syncItemOf("meditations", "2026-12-07", at, map[string]any{"answers": []string{"Sa fidélité"}}))
	require.Empty(t, readSync(t, router, other.Token, 0).Items)
	// the other one's item of the same place is theirs
	pushSyncItems(t, router, other.Token,
		syncItemOf("meditations", "2026-12-07", at.Add(time.Hour), map[string]any{"answers": []string{"autre"}}))
	mine := readSync(t, router, grace.Token, 0)
	require.Len(t, mine.Items, 1)
	require.Contains(t, string(mine.Items[0].Data), "Sa fidélité")

	// what the database keeps can't be read
	rows, err := testStore.ListSyncItemsAfter(context.Background(), db.ListSyncItemsAfterParams{UserID: grace.ID, Seq: 0, Size: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotContains(t, string(rows[0].Data), "fidélité")

	// nor without the key
	unset := send(t, newTestRouter(t), http.MethodGet, grace.Token, "/v1/sync", nil)
	require.Equal(t, http.StatusServiceUnavailable, unset.Code)
	require.Contains(t, unset.Body.String(), "SYNC_UNAVAILABLE")

	// and they go with the account
	require.NoError(t, testStore.DeleteAccountTx(context.Background(), grace.ID))
	count, err := testStore.CountSyncItems(context.Background(), grace.ID)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestSyncReadsInPages(t *testing.T) {
	router := newSyncTestRouter(t)
	grace := registerMember(t, router, nil)
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	items := make([]map[string]any, 5)
	for i := range items {
		items[i] = syncItemOf("bible_plan_read", fmt.Sprintf("GEN.%d", i+1), at, map[string]any{})
	}
	pushSyncItems(t, router, grace.Token, items...)

	first := decode[syncPage](t, send(t, router, http.MethodGet, grace.Token, "/v1/sync?limit=3", nil))
	require.Len(t, first.Items, 3)
	require.True(t, first.More)
	rest := decode[syncPage](t, send(t, router, http.MethodGet, grace.Token, fmt.Sprintf("/v1/sync?limit=3&after=%d", first.Next), nil))
	require.Len(t, rest.Items, 2)
	require.False(t, rest.More)
	require.Equal(t, "GEN.5", rest.Items[1].Key)
}

func TestSyncRefusesWhatItCantKeep(t *testing.T) {
	router := newSyncTestRouter(t)
	grace := registerMember(t, router, nil)
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	for name, item := range map[string]map[string]any{
		"collection":    syncItemOf("Bible Marks", "JHN.3.16", at, 1),
		"empty key":     syncItemOf("bible_marks", "", at, 1),
		"long key":      syncItemOf("bible_marks", strings.Repeat("k", maxSyncKey+1), at, 1),
		"no date":       {"collection": "bible_marks", "key": "JHN.3.16", "data": 1},
		"too much data": syncItemOf("bible_notes", "JHN.3.16", at, strings.Repeat("n", maxSyncData)),
	} {
		response := send(t, router, http.MethodPost, grace.Token, "/v1/sync", map[string]any{"items": []any{item}})
		require.Equal(t, http.StatusBadRequest, response.Code, name)
	}

	tooMany := make([]map[string]any, maxSyncPush+1)
	for i := range tooMany {
		tooMany[i] = syncItemOf("bible_plan_read", fmt.Sprintf("GEN.%d", i), at, 1)
	}
	require.Equal(t, http.StatusBadRequest,
		send(t, router, http.MethodPost, grace.Token, "/v1/sync", map[string]any{"items": tooMany}).Code)
	// a refused push keeps nothing
	require.Empty(t, readSync(t, router, grace.Token, 0).Items)

	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, grace.Token, "/v1/sync?after=-1", nil).Code)
	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, grace.Token, "/v1/sync?limit=5000", nil).Code)
	require.Equal(t, http.StatusUnauthorized, send(t, router, http.MethodGet, "", "/v1/sync", nil).Code)
}
