// Package brevo talks to Brevo (https://developers.brevo.com), which carries
// the emails of CMFI Connect: the automatic ones, one by one (the
// transactional API), and the campaigns of the admins (a list of contacts, a
// campaign, its figures). Brevo learns an address and a first name, never the
// church nor anything of the member's spiritual life.
package brevo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultURL = "https://api.brevo.com"

	// FirstName is the attribute of a contact that holds the first name: ours,
	// the default one changes with the language of the Brevo account (PRENOM,
	// FIRSTNAME).
	FirstName = "CMFI_PRENOM"
	// folderName groups the lists of the campaigns in Brevo.
	folderName = "CMFI Connect"
)

var (
	// ErrUnknown: no answer; the email may have left. Sent again with the
	// same key within [KeyLifetime], it leaves once.
	ErrUnknown = errors.New("brevo: no answer")
	// ErrPaused: nothing can leave for now, whatever the email (the key is
	// refused, the credits of the day are used up, too many calls).
	ErrPaused = errors.New("brevo: sending is paused")
)

// KeyLifetime: how long Brevo remembers the key of an email (30 minutes),
// with a margin.
const KeyLifetime = 25 * time.Minute

// RefusedError: Brevo refused this request, and will again.
type RefusedError struct {
	Status  int
	Code    string
	Message string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("brevo: refused (%d %s): %s", e.Status, e.Code, e.Message)
}

// Address: who sends or receives.
type Address struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

type Client struct {
	url     string
	key     string
	sender  Address
	replyTo string
	http    *http.Client
}

// New: [sender] is an address of a domain authenticated in Brevo; the
// answers of the members go to it.
func New(address, key string, sender Address) *Client {
	if address == "" {
		address = DefaultURL
	}
	return &Client{
		url:     strings.TrimSuffix(address, "/") + "/v3",
		key:     key,
		sender:  sender,
		replyTo: sender.Email,
		http: &http.Client{
			Timeout: 20 * time.Second,
			// the key never follows a redirect to another host
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// call sends [body] as JSON and reads the answer in [into] (nil: ignored).
func (c *Client) call(ctx context.Context, method, path string, body, into any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.url+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("api-key", c.key)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if into == nil || len(data) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnknown, err)
		}
		return json.Unmarshal(data, into)
	}
	return refusal(response.StatusCode, data)
}

// refusal: what an error answer means for the sending.
func refusal(status int, data []byte) error {
	refused := &RefusedError{Status: status}
	var body struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &body) == nil {
		refused.Code, refused.Message = body.Code, body.Message
	}
	switch {
	case status == http.StatusUnauthorized, status == http.StatusPaymentRequired,
		status == http.StatusForbidden, status == http.StatusTooManyRequests,
		refused.Code == "not_enough_credits", refused.Code == "account_under_validation",
		refused.Code == "permission_denied":
		return fmt.Errorf("%w: %w", ErrPaused, refused)
	case status >= 500:
		return fmt.Errorf("%w: %w", ErrUnknown, refused)
	}
	return refused
}

func isStatus(err error, status int) bool {
	refused, ok := errors.AsType[*RefusedError](err)
	return ok && refused.Status == status
}

// ----- the automatic emails -----

// Message is one email to one member.
type Message struct {
	To      Address
	Subject string
	HTML    string
	Text    string
	// Tag names the kind of email in Brevo's figures
	Tag string
	// Key (a UUID) makes sending it twice harmless, for [KeyLifetime]
	Key string
}

// Send gives the email to Brevo and returns its id there ("" when Brevo had
// it already: the first answer was lost).
func (c *Client) Send(ctx context.Context, message Message) (string, error) {
	body := map[string]any{
		"sender":      c.sender,
		"replyTo":     Address{Email: c.replyTo},
		"to":          []Address{message.To},
		"subject":     message.Subject,
		"htmlContent": message.HTML,
		"textContent": message.Text,
		"headers":     map[string]string{"idempotencyKey": message.Key},
	}
	if message.Tag != "" {
		body["tags"] = []string{message.Tag}
	}
	var answer struct {
		MessageID string `json:"messageId"`
	}
	err := c.call(ctx, http.MethodPost, "/smtp/email", body, &answer)
	if refused, ok := errors.AsType[*RefusedError](err); ok && refused.Code == "duplicate_parameter" {
		return "", nil
	}
	return answer.MessageID, err
}

// ----- the contacts of the campaigns -----

// SaveContact puts a member in the list [list]. It never subscribes again
// someone who left ([AllowContact] does, when they ask).
func (c *Client) SaveContact(ctx context.Context, email, firstName string, list int64) error {
	return c.call(ctx, http.MethodPost, "/contacts", map[string]any{
		"email":         email,
		"attributes":    map[string]string{FirstName: firstName},
		"listIds":       []int64{list},
		"updateEnabled": true,
	}, nil)
}

// AllowContact lets the campaigns reach again a member who said yes after
// having left. Nothing to do for one Brevo doesn't know.
func (c *Client) AllowContact(ctx context.Context, email string) error {
	return c.setBlocked(ctx, email, false)
}

// BlockContact: the member doesn't want the campaigns any more.
func (c *Client) BlockContact(ctx context.Context, email string) error {
	return c.setBlocked(ctx, email, true)
}

func (c *Client) setBlocked(ctx context.Context, email string, blocked bool) error {
	err := c.call(ctx, http.MethodPut, "/contacts/"+url.PathEscape(email),
		map[string]any{"emailBlacklisted": blocked}, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// DeleteContact forgets a member (their account is deleted).
func (c *Client) DeleteContact(ctx context.Context, email string) error {
	err := c.call(ctx, http.MethodDelete, "/contacts/"+url.PathEscape(email), nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// CreateList makes an empty list named [name].
func (c *Client) CreateList(ctx context.Context, name string) (int64, error) {
	folder, err := c.folder(ctx)
	if err != nil {
		return 0, err
	}
	var created struct {
		ID int64 `json:"id"`
	}
	err = c.call(ctx, http.MethodPost, "/contacts/lists", map[string]any{"name": name, "folderId": folder}, &created)
	return created.ID, err
}

func (c *Client) folder(ctx context.Context) (int64, error) {
	var page struct {
		Folders []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"folders"`
	}
	if err := c.call(ctx, http.MethodGet, "/contacts/folders?limit=50", nil, &page); err != nil {
		return 0, err
	}
	for _, folder := range page.Folders {
		if folder.Name == folderName {
			return folder.ID, nil
		}
	}
	var created struct {
		ID int64 `json:"id"`
	}
	err := c.call(ctx, http.MethodPost, "/contacts/folders", map[string]string{"name": folderName}, &created)
	return created.ID, err
}

// DeleteList forgets a list, not its contacts.
func (c *Client) DeleteList(ctx context.Context, id int64) error {
	err := c.call(ctx, http.MethodDelete, "/contacts/lists/"+strconv.FormatInt(id, 10), nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// ----- the campaigns -----

// Campaign goes to every contact of [List].
type Campaign struct {
	Name    string
	Subject string
	HTML    string
	List    int64
}

func (c *Client) CreateCampaign(ctx context.Context, campaign Campaign) (int64, error) {
	body := map[string]any{
		"name":        campaign.Name,
		"subject":     campaign.Subject,
		"sender":      c.sender,
		"replyTo":     c.replyTo,
		"htmlContent": campaign.HTML,
		"recipients":  map[string]any{"listIds": []int64{campaign.List}},
	}
	var created struct {
		ID int64 `json:"id"`
	}
	err := c.call(ctx, http.MethodPost, "/emailCampaigns", body, &created)
	return created.ID, err
}

func (c *Client) SendCampaign(ctx context.Context, id int64) error {
	return c.call(ctx, http.MethodPost, fmt.Sprintf("/emailCampaigns/%d/sendNow", id), nil, nil)
}

// Stats: the figures of a campaign, in people.
type Stats struct {
	// draft, queued, in_process, in_review, sent, suspended…
	Status       string
	Delivered    int32
	Opened       int32
	Clicked      int32
	Unsubscribed int32
	Bounced      int32
	Complaints   int32
}

func (c *Client) CampaignStats(ctx context.Context, id int64) (Stats, error) {
	var answer struct {
		Status     string `json:"status"`
		Statistics struct {
			Global struct {
				Delivered      int32 `json:"delivered"`
				UniqueViews    int32 `json:"uniqueViews"`
				UniqueClicks   int32 `json:"uniqueClicks"`
				Unsubscription int32 `json:"unsubscriptions"`
				HardBounces    int32 `json:"hardBounces"`
				SoftBounces    int32 `json:"softBounces"`
				Complaints     int32 `json:"complaints"`
			} `json:"globalStats"`
		} `json:"statistics"`
	}
	path := fmt.Sprintf("/emailCampaigns/%d?statistics=globalStats&excludeHtmlContent=true", id)
	if err := c.call(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return Stats{}, err
	}
	global := answer.Statistics.Global
	return Stats{
		Status:       answer.Status,
		Delivered:    global.Delivered,
		Opened:       global.UniqueViews,
		Clicked:      global.UniqueClicks,
		Unsubscribed: global.Unsubscription,
		Bounced:      global.HardBounces + global.SoftBounces,
		Complaints:   global.Complaints,
	}, nil
}

// ----- the account -----

// Webhook types, and the events each one tells us.
var webhookEvents = map[string][]string{
	"transactional": {"delivered", "hardBounce", "blocked", "spam", "invalid", "unsubscribed"},
	"marketing":     {"hardBounce", "spam", "unsubscribed"},
}

// Setup prepares the account, and changes nothing the next times: the
// attribute of the first name, and the webhooks that tell [webhookURL] (with
// [token]) the addresses that don't exist and the members who leave. Without
// address or token, no webhook.
func (c *Client) Setup(ctx context.Context, webhookURL, token string) error {
	err := c.call(ctx, http.MethodPost, "/contacts/attributes/normal/"+FirstName,
		map[string]string{"type": "text"}, nil)
	// 400: it exists already
	if err != nil && !isStatus(err, http.StatusBadRequest) {
		return err
	}
	if webhookURL == "" || token == "" {
		return nil
	}
	for _, kind := range []string{"transactional", "marketing"} {
		known, err := c.hasWebhook(ctx, kind, webhookURL)
		if err != nil {
			return err
		}
		if known {
			continue
		}
		if err := c.call(ctx, http.MethodPost, "/webhooks", map[string]any{
			"type":        kind,
			"url":         webhookURL,
			"description": "CMFI Connect",
			"events":      webhookEvents[kind],
			"auth":        map[string]string{"type": "bearer", "token": token},
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) hasWebhook(ctx context.Context, kind, address string) (bool, error) {
	var page struct {
		Webhooks []struct {
			URL string `json:"url"`
		} `json:"webhooks"`
	}
	err := c.call(ctx, http.MethodGet, "/webhooks?type="+kind, nil, &page)
	// an account without any webhook answers an error, not an empty list
	if refused, ok := errors.AsType[*RefusedError](err); ok && refused.Code == "document_not_found" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, webhook := range page.Webhooks {
		if webhook.URL == address {
			return true, nil
		}
	}
	return false, nil
}
