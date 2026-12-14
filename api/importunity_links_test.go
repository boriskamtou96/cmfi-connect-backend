package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func shareLink(t *testing.T, router http.Handler, sharer member, topic importunityDetailResponse) string {
	response := send(t, router, http.MethodPost, sharer.Token, importunityPath(topic, "/link"), nil)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	code := decode[importunityLinkResponse](t, response).Code
	require.Regexp(t, "^[a-z2-7]{16}$", code)
	return code
}

func linkPath(code string) string {
	return "/v1/prayer/importunities/link/" + code
}

func TestATopicIsJoinedThroughItsLink(t *testing.T) {
	router := newTestRouter(t)
	boris := registerMember(t, router, nil)
	marie := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	topic := createImportunity(t, router, boris.Token, 100)

	// only who prays shares it
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodPost, marie.Token, importunityPath(topic, "/link"), nil).Code)
	inviteTo(t, router, boris, topic, paul)
	require.Equal(t, http.StatusForbidden, send(t, router, http.MethodPost, paul.Token, importunityPath(topic, "/link"), nil).Code)

	code := shareLink(t, router, boris, topic)
	require.Equal(t, code, shareLink(t, router, boris, topic), "the same link each time")

	// Marie sees it before joining, without the names of who prays
	seen := get(t, router, marie.Token, linkPath(code), nil)
	require.Equal(t, http.StatusOK, seen.Code, seen.Body.String())
	require.NotContains(t, seen.Body.String(), `"members"`)
	preview := decode[importunityResponse](t, seen)
	require.Equal(t, "invited", preview.MyStatus)
	require.Equal(t, boris.Username, preview.Owner.Username)
	require.Equal(t, int32(1), preview.Participants)
	require.False(t, preview.Shareable)
	require.Empty(t, decode[[]importunityResponse](t, get(t, router, marie.Token, "/v1/prayer/importunities", nil)))

	joined := send(t, router, http.MethodPost, marie.Token, linkPath(code)+"/join", nil)
	require.Equal(t, http.StatusOK, joined.Code, joined.Body.String())
	require.Equal(t, int32(2), decode[importunityDetailResponse](t, joined).Participants)
	require.True(t, decode[importunityDetailResponse](t, joined).Shareable)
	// twice changes nothing, and she can share it in her turn
	again := send(t, router, http.MethodPost, marie.Token, linkPath(code)+"/join", nil)
	require.Equal(t, int32(2), decode[importunityDetailResponse](t, again).Participants)
	require.Equal(t, code, shareLink(t, router, marie, topic))

	// an invited member joins the same way, one who left comes back
	require.Equal(t, int32(3), decode[importunityDetailResponse](t,
		send(t, router, http.MethodPost, paul.Token, linkPath(code)+"/join", nil)).Participants)
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, paul.Token, importunityPath(topic, "/membership"), nil).Code)
	require.Equal(t, http.StatusOK, send(t, router, http.MethodPost, paul.Token, linkPath(code)+"/join", nil).Code)
}

func TestALinkIsStoppedByItsAuthorOrByClosingTheTopic(t *testing.T) {
	router := newTestRouter(t)
	boris := registerMember(t, router, nil)
	marie := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	topic := createImportunity(t, router, boris.Token, 100)
	code := shareLink(t, router, boris, topic)
	require.Equal(t, http.StatusOK, send(t, router, http.MethodPost, marie.Token, linkPath(code)+"/join", nil).Code)

	require.Equal(t, http.StatusForbidden, send(t, router, http.MethodDelete, marie.Token, importunityPath(topic, "/link"), nil).Code)
	require.Equal(t, http.StatusNoContent, send(t, router, http.MethodDelete, boris.Token, importunityPath(topic, "/link"), nil).Code)
	require.Equal(t, http.StatusNotFound, get(t, router, paul.Token, linkPath(code), nil).Code)
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodPost, paul.Token, linkPath(code)+"/join", nil).Code)

	fresh := shareLink(t, router, marie, topic)
	require.NotEqual(t, code, fresh)

	closed := send(t, router, http.MethodPut, boris.Token, importunityPath(topic, ""),
		map[string]any{"title": topic.Title, "goal": 100, "status": "closed"})
	require.Equal(t, http.StatusOK, closed.Code, closed.Body.String())
	refused := send(t, router, http.MethodPost, paul.Token, linkPath(fresh)+"/join", nil)
	require.Equal(t, http.StatusConflict, refused.Code)
	require.Equal(t, "IMPORTUNITY_CLOSED", errorCode(t, refused))
	// who prays already still finds it
	require.Equal(t, http.StatusOK, get(t, router, marie.Token, linkPath(fresh), nil).Code)
	require.Equal(t, http.StatusConflict, send(t, router, http.MethodPost, boris.Token, importunityPath(topic, "/link"), nil).Code)
}

func TestABlockHidesTheLinkEitherWay(t *testing.T) {
	router := newTestRouter(t)
	boris := registerMember(t, router, nil)
	marie := registerMember(t, router, nil)
	paul := registerMember(t, router, nil)
	topic := createImportunity(t, router, boris.Token, 100)
	code := shareLink(t, router, boris, topic)

	block := func(by, of member) {
		response := send(t, router, http.MethodPost, by.Token, "/v1/members/"+of.Username+"/block", nil)
		require.Less(t, response.Code, 300, response.Body.String())
	}
	block(boris, marie)
	block(paul, boris)
	for _, blocked := range []member{marie, paul} {
		require.Equal(t, http.StatusNotFound, get(t, router, blocked.Token, linkPath(code), nil).Code)
		require.Equal(t, http.StatusNotFound, send(t, router, http.MethodPost, blocked.Token, linkPath(code)+"/join", nil).Code)
	}
}
