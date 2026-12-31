package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/gin-gonic/gin"
)

// brevoEvent: what the server reads of an event of Brevo, for an automatic
// email (with its message-id) or a campaign (with its camp_id).
type brevoEvent struct {
	Event     string `json:"event"`
	Email     string `json:"email"`
	MessageID string `json:"message-id"`
	Reason    string `json:"reason"`
}

// POST /v1/webhooks/brevo: an email arrived, an address refuses them, a
// member leaves. Brevo doesn't sign: believed only with the token the server
// gave it (BREVO_WEBHOOK_TOKEN).
func (s *Server) brevoWebhook(c *gin.Context) {
	secret := s.config.Email.WebhookToken
	if secret == "" {
		c.JSON(http.StatusServiceUnavailable, NewErrorResponse(http.StatusServiceUnavailable,
			"UNAVAILABLE", fmt.Errorf("the webhook is not set up")))
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("Authorization")), []byte("Bearer "+secret)) != 1 {
		logFor(c).Warn("brevo webhook refused: bad authorization")
		unauthorizedError(c)
		return
	}
	var event brevoEvent
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(data, &event)
	}
	if err != nil {
		badRequestError(c, err)
		return
	}
	// anything else than a 200 and Brevo sends it again later
	if err := s.takeBrevoEvent(c, event); err != nil {
		internalServerError(c, err)
		return
	}
	logFor(c).Info("brevo event", "event", event.Event, "message_id", event.MessageID)
	c.JSON(http.StatusOK, gin.H{"received": true})
}

func (s *Server) takeBrevoEvent(ctx context.Context, event brevoEvent) error {
	address := strings.ToLower(strings.TrimSpace(event.Email))
	outcome := func(status string) error {
		_, err := s.store.SetEmailOutcome(ctx, db.SetEmailOutcomeParams{
			MessageID: event.MessageID, Status: status, Error: event.Reason,
		})
		return err
	}
	block := func(reason string) error {
		return s.store.BlockEmailAddress(ctx, db.BlockEmailAddressParams{Address: address, Reason: reason})
	}
	stopNews := func(source string) error {
		return s.store.StopNewsOfAddress(ctx, db.StopNewsOfAddressParams{Address: address, Source: source})
	}
	switch event.Event {
	case "delivered":
		return outcome("delivered")
	case "hard_bounce", "invalid_email":
		if err := outcome("bounced"); err != nil {
			return err
		}
		return block(event.Event)
	case "blocked":
		// refused by the server of the address, or by Brevo itself
		return outcome("bounced")
	case "spam":
		if err := block("spam"); err != nil {
			return err
		}
		return stopNews(newsComplaint)
	case "unsubscribe", "unsubscribed":
		return stopNews(newsUnsubscribed)
	}
	return nil
}
