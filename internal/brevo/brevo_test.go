package brevo

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type asked struct {
	method, path string
	body         map[string]any
}

// fakeBrevo answers each request with [answer] and keeps what was asked.
func fakeBrevo(t *testing.T, answer func(method, path string) (int, string)) (*Client, *[]asked) {
	requests := &[]asked{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "key-test" {
			t.Errorf("api-key: %q", r.Header.Get("api-key"))
		}
		request := asked{method: r.Method, path: r.URL.RequestURI()}
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			if err := json.Unmarshal(data, &request.body); err != nil {
				t.Errorf("body: %v", err)
			}
		}
		*requests = append(*requests, request)
		status, body := answer(r.Method, r.URL.RequestURI())
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return New(server.URL, "key-test", Address{Email: "contact@cmfi-connect.com", Name: "CMFI Connect"}), requests
}

func always(status int, body string) func(string, string) (int, string) {
	return func(string, string) (int, string) { return status, body }
}

var hello = Message{To: Address{Email: "grace@example.com", Name: "Grâce"}, Subject: "Bienvenue", HTML: "<p>Bonjour</p>", Text: "Bonjour", Tag: "welcome", Key: "0b0c"}

func TestSend(t *testing.T) {
	client, requests := fakeBrevo(t, always(201, `{"messageId":"<1@brevo>"}`))
	id, err := client.Send(context.Background(), hello)
	require.NoError(t, err)
	require.Equal(t, "<1@brevo>", id)
	request := (*requests)[0]
	require.Equal(t, "POST /v3/smtp/email", request.method+" "+request.path)
	require.Equal(t, map[string]any{"idempotencyKey": "0b0c"}, request.body["headers"])
	require.Equal(t, []any{"welcome"}, request.body["tags"])
	require.Equal(t, []any{map[string]any{"email": "grace@example.com", "name": "Grâce"}}, request.body["to"])
}

func TestSentAlreadyIsSent(t *testing.T) {
	client, _ := fakeBrevo(t, always(400, `{"code":"duplicate_parameter","message":"idempotencyKey"}`))
	id, err := client.Send(context.Background(), hello)
	require.NoError(t, err)
	require.Empty(t, id)
}

func TestWhatAnErrorMeans(t *testing.T) {
	for _, one := range []struct {
		status int
		body   string
		want   error
	}{
		{401, `{"code":"unauthorized"}`, ErrPaused},
		{402, `{"code":"not_enough_credits"}`, ErrPaused},
		{400, `{"code":"not_enough_credits"}`, ErrPaused},
		{429, ``, ErrPaused},
		{503, `<html>`, ErrUnknown},
	} {
		client, _ := fakeBrevo(t, always(one.status, one.body))
		_, err := client.Send(context.Background(), hello)
		require.ErrorIs(t, err, one.want, "%d %s", one.status, one.body)
	}

	client, _ := fakeBrevo(t, always(400, `{"code":"invalid_parameter","message":"email is not valid"}`))
	_, err := client.Send(context.Background(), hello)
	var refused *RefusedError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "invalid_parameter", refused.Code)
	require.NotErrorIs(t, err, ErrPaused)

	// nobody answers
	silent := New("http://127.0.0.1:1", "key-test", Address{})
	_, err = silent.Send(context.Background(), hello)
	require.ErrorIs(t, err, ErrUnknown)
}

func TestContacts(t *testing.T) {
	client, requests := fakeBrevo(t, always(404, `{"code":"document_not_found"}`))
	require.NoError(t, client.DeleteContact(context.Background(), "a+b@example.com"))
	require.NoError(t, client.AllowContact(context.Background(), "a+b@example.com"))
	require.Equal(t, "/v3/contacts/a+b@example.com", (*requests)[0].path)
	require.Equal(t, map[string]any{"emailBlacklisted": false}, (*requests)[1].body)

	client, requests = fakeBrevo(t, always(201, `{"id":3}`))
	require.NoError(t, client.SaveContact(context.Background(), "a@example.com", "Grâce", 7))
	body := (*requests)[0].body
	require.Equal(t, map[string]any{FirstName: "Grâce"}, body["attributes"])
	// a member who left is never subscribed again by a campaign
	require.NotContains(t, body, "emailBlacklisted")
}

func TestACampaign(t *testing.T) {
	client, requests := fakeBrevo(t, func(method, path string) (int, string) {
		switch method + " " + path {
		case "GET /v3/contacts/folders?limit=50":
			return 200, `{"folders":[{"id":1,"name":"Autre"},{"id":4,"name":"CMFI Connect"}]}`
		case "POST /v3/contacts/lists":
			return 201, `{"id":9}`
		case "POST /v3/emailCampaigns":
			return 201, `{"id":21}`
		case "POST /v3/emailCampaigns/21/sendNow":
			return 204, ``
		case "GET /v3/emailCampaigns/21?statistics=globalStats&excludeHtmlContent=true":
			return 200, `{"status":"sent","statistics":{"globalStats":{"delivered":190,"uniqueViews":80,"uniqueClicks":12,"unsubscriptions":2,"hardBounces":3,"softBounces":1,"complaints":0}}}`
		}
		return 500, ``
	})
	ctx := context.Background()
	list, err := client.CreateList(ctx, "Pâques 1")
	require.NoError(t, err)
	require.EqualValues(t, 9, list)
	require.EqualValues(t, 4, (*requests)[1].body["folderId"])
	id, err := client.CreateCampaign(ctx, Campaign{Name: "Pâques 1", Subject: "Pâques", HTML: "<p>", List: list})
	require.NoError(t, err)
	require.NoError(t, client.SendCampaign(ctx, id))
	stats, err := client.CampaignStats(ctx, id)
	require.NoError(t, err)
	require.Equal(t, Stats{Status: "sent", Delivered: 190, Opened: 80, Clicked: 12, Unsubscribed: 2, Bounced: 4}, stats)
}

func TestSetupTwiceChangesNothing(t *testing.T) {
	const hook = "https://api.cmfi-connect.com/v1/webhooks/brevo"
	made := map[string]bool{}
	client, requests := fakeBrevo(t, func(method, path string) (int, string) {
		switch {
		case path == "/v3/contacts/attributes/normal/CMFI_PRENOM":
			if made["attribute"] {
				return 400, `{"code":"invalid_parameter"}`
			}
			made["attribute"] = true
			return 201, ``
		case method == http.MethodGet:
			if made["webhooks"] {
				return 200, `{"webhooks":[{"url":"` + hook + `"}]}`
			}
			return 400, `{"code":"document_not_found","message":"Webhook record does not exist"}`
		}
		return 201, `{"id":1}`
	})
	require.NoError(t, client.Setup(context.Background(), hook, "secret"))
	require.Len(t, *requests, 5)
	require.Equal(t, map[string]any{"type": "bearer", "token": "secret"}, (*requests)[2].body["auth"])
	made["webhooks"] = true
	require.NoError(t, client.Setup(context.Background(), hook, "secret"))
	require.Len(t, *requests, 8)
}
