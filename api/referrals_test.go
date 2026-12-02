package api

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// premiumUntil: the end of the Premium [token] has from here (nil: none).
func premiumUntil(t *testing.T, router http.Handler, token string) *time.Time {
	t.Helper()
	response := send(t, router, http.MethodGet, token, "/v1/premium/status", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[struct {
		Until *time.Time `json:"until"`
	}](t, response).Until
}

func referralsOf(t *testing.T, router http.Handler, token string) referralsResponse {
	t.Helper()
	response := get(t, router, token, "/v1/referrals/me", nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	return decode[referralsResponse](t, response)
}

// backdateReferral: the invitation of [inviteeID] made [days] ago, as if
// the member had signed up then.
func backdateReferral(t *testing.T, inviteeID int64, days int) {
	t.Helper()
	conn, err := sql.Open(dbDriver, testDSN())
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(context.Background(),
		"UPDATE referrals SET created_at = now() - make_interval(days => $2) WHERE invitee_id = $1", inviteeID, days)
	require.NoError(t, err)
}

func fillDays(t *testing.T, router http.Handler, token string, offsets ...int) {
	t.Helper()
	for _, offset := range offsets {
		saved := saveDay(t, router, token, day(offset), map[string]any{"note": "", "entries": []any{}})
		require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	}
}

func TestReferralInvitationShowsTheFirstNameOnly(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)

	response := get(t, router, "", "/v1/invitations/"+paul.Username, nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, map[string]any{"first_name": paul.FirstName}, decode[map[string]any](t, response))

	require.Equal(t, http.StatusNotFound, get(t, router, "", "/v1/invitations/nobody.here.42", nil).Code)
}

func TestReferralIsRecordedAtSignUp(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)

	registerMember(t, router, map[string]string{"invited_by": "@" + paul.Username})
	require.Equal(t, 1, referralsOf(t, router, paul.Token).Invited)

	// unknown or oneself: the account is made, nothing more
	registerMember(t, router, map[string]string{"invited_by": "nobody.here.42"})
	require.Equal(t, 1, referralsOf(t, router, paul.Token).Invited)
	stats := referralsOf(t, router, paul.Token)
	require.Equal(t, 0, stats.Active)
	require.Equal(t, 12, stats.MaxMonths)
}

func TestReferralAsDiscipleAsksTheInviter(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)

	body := map[string]any{
		"first_name": uniqueName(), "last_name": uniqueName(),
		"phone_number": fmt.Sprintf("+2376%08d", rand.IntN(100_000_000)), "hash_password": "Secret123",
		"invited_by": paul.Username, "as_disciple": true,
	}
	created := send(t, router, http.MethodPost, "", "/v1/users/register", body)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	grace := decode[userResponse](t, created)
	t.Cleanup(func() { _ = testStore.DeleteUser(context.Background(), grace.ID) })

	requests := decode[[]authorityRequestResponse](t, get(t, router, paul.Token, "/v1/authorities/requests", nil))
	require.Len(t, requests, 1)
	require.True(t, requests[0].IsDiscipleMaker)
	require.Equal(t, authorityPending, requests[0].Status)
	require.Equal(t, body["first_name"], requests[0].From.FirstName)
}

func TestReferralRewardsBothAfterAWeek(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)
	grace := registerMember(t, router, map[string]string{"invited_by": paul.Username})

	// a week of past days filled at once, the day of the sign-up: not a week
	fillDays(t, router, grace.Token, -6, -5, -4, -3, -2, -1, 0)
	time.Sleep(300 * time.Millisecond)
	require.Nil(t, premiumUntil(t, router, grace.Token))
	require.Equal(t, 0, referralsOf(t, router, paul.Token).Active)

	// signed up 10 days ago: 7 days filled since
	backdateReferral(t, grace.ID, 10)
	fillDays(t, router, grace.Token, -9, -8, -7)
	require.Eventually(t, func() bool {
		return premiumUntil(t, router, grace.Token) != nil && premiumUntil(t, router, paul.Token) != nil
	}, 5*time.Second, 50*time.Millisecond)
	stats := referralsOf(t, router, paul.Token)
	require.Equal(t, 1, stats.Active)
	require.Equal(t, 1, stats.MonthsThisYear)

	// once only
	paulUntil := premiumUntil(t, router, paul.Token)
	fillDays(t, router, grace.Token, -10)
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, paulUntil.Unix(), premiumUntil(t, router, paul.Token).Unix())
}

func TestReferralIsNotRewardedAfter30Days(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)
	grace := registerMember(t, router, map[string]string{"invited_by": paul.Username})
	backdateReferral(t, grace.ID, 31)

	fillDays(t, router, grace.Token, -7, -6, -5, -4, -3, -2, -1, 0)
	time.Sleep(300 * time.Millisecond)
	require.Nil(t, premiumUntil(t, router, grace.Token))
	require.Equal(t, 0, referralsOf(t, router, paul.Token).Active)
}

func TestReferralInviterCapIs12MonthsAYear(t *testing.T) {
	router := newTestRouter(t)
	paul := registerMember(t, router, nil)
	conn, err := sql.Open(dbDriver, testDSN())
	require.NoError(t, err)
	defer conn.Close()
	// 12 invitations rewarded this year already
	for range referralMaxMonths {
		other := registerMember(t, router, nil)
		_, err := conn.ExecContext(context.Background(),
			"INSERT INTO referrals (inviter_id, invitee_id, rewarded_at) VALUES ($1, $2, now())", paul.ID, other.ID)
		require.NoError(t, err)
	}
	grace := registerMember(t, router, map[string]string{"invited_by": paul.Username})
	backdateReferral(t, grace.ID, 10)

	fillDays(t, router, grace.Token, -9, -8, -7, -6, -5, -4, -3)
	require.Eventually(t, func() bool { return premiumUntil(t, router, grace.Token) != nil },
		5*time.Second, 50*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	require.Nil(t, premiumUntil(t, router, paul.Token))
	require.Equal(t, 12, referralsOf(t, router, paul.Token).MonthsThisYear)
}
