// Package mails writes the emails of CMFI Connect: the automatic ones
// (welcome, Premium, receipts…) in the 7 languages of the app, and the
// campaigns of the admins. « Nuit et or », like the app: a night-blue sky at
// the top, a calm white page under it, gold for what matters. Tables and
// inline styles, because Outlook and Gmail read little else.
package mails

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed texts/*.json
var textFiles embed.FS

//go:embed layout.html
var layoutFile string

// The automatic emails.
const (
	Welcome       = "welcome"
	Premium       = "premium"
	Receipt       = "receipt"
	PremiumEnding = "premium_ending"
	Password      = "password"
)

// Languages: those of the texts, French first.
var Languages = []string{"fr", "en", "de", "es", "ar", "zh", "hi"}

// zone: the dates are those of Yaoundé, as in the notifications.
var zone = time.FixedZone("WAT", 3600)

// Data is what an email says besides its text, kept with it in the queue.
type Data struct {
	// Premium: the plan, its end (nil: for life), a trial, a renewal, the
	// store it was bought in ("App Store", "" for the website)
	Plan    string     `json:"plan,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
	Trial   bool       `json:"trial,omitempty"`
	Renewal bool       `json:"renewal,omitempty"`
	Store   string     `json:"store,omitempty"`
	// a payment
	Amount    int64      `json:"amount,omitempty"`
	Currency  string     `json:"currency,omitempty"`
	Reference string     `json:"reference,omitempty"`
	At        *time.Time `json:"at,omitempty"`
	// a paid event: its number, name and the people registered (a donation
	// without them)
	EventID int64  `json:"event_id,omitempty"`
	Event   string `json:"event,omitempty"`
	People  int32  `json:"people,omitempty"`
}

// Member is who reads the email.
type Member struct {
	FirstName string
	Username  string
	Language  string
	// the page where they ask for the news, "" when they already get them
	NewsURL string
}

// Site: the public pages the emails lead to.
type Site struct {
	// "https://cmfi-connect.com"
	URL     string
	Support string
}

// Rendered is an email ready to leave.
type Rendered struct {
	Subject string
	HTML    string
	Text    string
}

type texts struct {
	Date      string            `json:"date"`
	Months    []string          `json:"months"`
	Thousands string            `json:"thousands"`
	Common    map[string]string `json:"common"`
	Labels    map[string]string `json:"labels"`
	Plans     map[string]string `json:"plans"`
	Welcome   struct {
		Subject        string      `json:"subject"`
		SubjectUnnamed string      `json:"subject_unnamed"`
		Preheader      string      `json:"preheader"`
		Eyebrow        string      `json:"eyebrow"`
		Title          string      `json:"title"`
		Intro          string      `json:"intro"`
		Steps          [][2]string `json:"steps"`
		NewsTitle      string      `json:"news_title"`
		NewsText       string      `json:"news_text"`
		NewsButton     string      `json:"news_button"`
	} `json:"welcome"`
	Premium struct {
		Subject        string   `json:"subject"`
		SubjectRenewed string   `json:"subject_renewed"`
		SubjectTrial   string   `json:"subject_trial"`
		Preheader      string   `json:"preheader"`
		PreheaderTrial string   `json:"preheader_trial"`
		Eyebrow        string   `json:"eyebrow"`
		Title          string   `json:"title"`
		TitleRenewed   string   `json:"title_renewed"`
		TitleTrial     string   `json:"title_trial"`
		Intro          string   `json:"intro"`
		IntroTrial     string   `json:"intro_trial"`
		BenefitsTitle  string   `json:"benefits_title"`
		Benefits       []string `json:"benefits"`
		Store          string   `json:"store"`
	} `json:"premium"`
	Receipt       map[string]string `json:"receipt"`
	PremiumEnding map[string]string `json:"premium_ending"`
	Password      map[string]string `json:"password"`
}

var (
	allTexts = loadTexts()
	layout   = template.Must(template.New("layout").Parse(layoutFile))
)

func loadTexts() map[string]texts {
	all := make(map[string]texts, len(Languages))
	for _, language := range Languages {
		data, err := textFiles.ReadFile("texts/" + language + ".json")
		if err != nil {
			panic(err)
		}
		var t texts
		if err := json.Unmarshal(data, &t); err != nil {
			panic(fmt.Errorf("texts/%s.json: %w", language, err))
		}
		all[language] = t
	}
	return all
}

// LanguageOf: the language of the texts for the one of a phone ("fr-CM",
// "pt"): its own, else French for a member of ours, like the notifications.
func LanguageOf(language string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(language)), "-")
	base, _, _ = strings.Cut(base, "_")
	if _, ok := allTexts[base]; ok {
		return base
	}
	return "fr"
}

// ----- the page -----

// page is what layout.html draws, from top to bottom; an empty part isn't
// drawn.
type page struct {
	Lang, Dir, Start, End string
	Subject, Preheader    string
	Site                  string
	// the picture of the top, its height for a width of 600
	Hero       string
	HeroHeight int
	Eyebrow    string
	Title      string
	Hello      string
	Paragraphs []string
	// a campaign: its text already in HTML, and its picture
	Body      template.HTML
	Image     string
	Steps     []step
	ListTitle string
	List      []string
	Rows      []row
	Button    *button
	After     string
	Ask       *ask
	Signoff   string
	Team      string
	Footer    footer
}

type step struct{ Icon, Title, Text, URL string }

type row struct{ Label, Value string }

type button struct {
	Label string
	URL   template.URL
}

// ask: the gold frame of the welcome, where the member says yes to the news.
type ask struct {
	Title, Text string
	Button      button
}

type footer struct {
	Tagline, Reason     string
	Help, Privacy       string
	HelpURL, PrivacyURL string
	Unsubscribe         string
	UnsubscribeURL      template.URL
}

// Page: the address of a page of the site ("/privacy") in [language].
func (s Site) Page(language, name string) string {
	prefix := ""
	if language != "fr" {
		prefix = "/" + language
	}
	return s.URL + prefix + name
}

// open: a link that opens the app on [to] ("bible/JHN.3.16"), or the page of
// the site that offers to install it.
func (s Site) open(to string) string {
	if to == "" {
		return s.URL + "/open"
	}
	return s.URL + "/open?to=" + url.QueryEscape(to)
}

func newPage(site Site, language string) page {
	t := allTexts[language]
	p := page{
		Lang: language, Dir: "ltr", Start: "left", End: "right",
		Site: site.URL, Hero: "night.jpg", HeroHeight: 132,
		Signoff: t.Common["signoff"], Team: t.Common["team"],
		Footer: footer{
			Tagline: t.Common["tagline"], Reason: t.Common["reason"],
			Help: t.Common["help"], HelpURL: site.Page(language, "/support"),
			Privacy: t.Common["privacy"], PrivacyURL: site.Page(language, "/privacy"),
		},
	}
	if language == "ar" {
		p.Dir, p.Start, p.End = "rtl", "right", "left"
	}
	return p
}

// Render writes the email [kind] for [member].
func Render(site Site, kind string, member Member, data Data) (Rendered, error) {
	language := LanguageOf(member.Language)
	t := allTexts[language]
	p := newPage(site, language)
	name := strings.TrimSpace(member.FirstName)
	p.Hello = t.Common["hello_unnamed"]
	if name != "" {
		p.Hello = strings.ReplaceAll(t.Common["hello"], "{name}", name)
	}

	switch kind {
	case Welcome:
		w := t.Welcome
		p.Subject = w.SubjectUnnamed
		if name != "" {
			p.Subject = strings.ReplaceAll(w.Subject, "{name}", name)
		}
		p.Preheader, p.Eyebrow, p.Title = w.Preheader, w.Eyebrow, w.Title
		p.Hero, p.HeroHeight = "welcome.jpg", 260
		p.Paragraphs = []string{w.Intro}
		for i, link := range []struct{ icon, to string }{
			{"report", "reports/today"}, {"prayer", "prayer/retreat"}, {"bible", "bible/JHN.1"},
		} {
			p.Steps = append(p.Steps, step{Icon: link.icon, Title: w.Steps[i][0], Text: w.Steps[i][1], URL: site.open(link.to)})
		}
		p.Button = &button{t.Common["open_app"], template.URL(site.open(""))}
		if member.Username != "" {
			p.Rows = []row{{t.Labels["username"], "@" + member.Username}}
		}
		if member.NewsURL != "" {
			p.Ask = &ask{w.NewsTitle, w.NewsText, button{w.NewsButton, template.URL(member.NewsURL)}}
		}

	case Premium:
		m := t.Premium
		p.Subject, p.Title, p.Preheader = m.Subject, m.Title, m.Preheader
		intro := m.Intro
		switch {
		case data.Trial:
			p.Subject, p.Title, p.Preheader, intro = m.SubjectTrial, m.TitleTrial, m.PreheaderTrial, m.IntroTrial
		case data.Renewal:
			p.Subject, p.Title = m.SubjectRenewed, m.TitleRenewed
		}
		p.Eyebrow = m.Eyebrow
		p.Hero, p.HeroHeight = "premium.jpg", 260
		p.Paragraphs = []string{intro}
		if !data.Renewal {
			p.ListTitle, p.List = m.BenefitsTitle, m.Benefits
		}
		if plan := t.Plans[data.Plan]; plan != "" {
			p.Rows = append(p.Rows, row{t.Labels["plan"], "Premium · " + plan})
		}
		until := t.Labels["lifetime"]
		if data.Until != nil {
			until = t.day(*data.Until)
		}
		// « À vie » is said once, by the plan
		if data.Until != nil || data.Plan != "lifetime" {
			p.Rows = append(p.Rows, row{t.Labels["until"], until})
		}
		p.Rows = append(p.Rows, t.payment(data)...)
		p.Button = &button{t.Common["open_app"], template.URL(site.open(""))}
		if data.Store != "" {
			p.After = strings.ReplaceAll(m.Store, "{store}", data.Store)
		}

	case Receipt:
		r := t.Receipt
		p.Preheader, p.Eyebrow = r["preheader"], r["eyebrow"]
		if data.EventID == 0 {
			p.Subject, p.Title = r["donation_subject"], r["donation_title"]
			p.Paragraphs = []string{r["donation_intro"]}
		} else {
			p.Subject = strings.ReplaceAll(r["event_subject"], "{event}", data.Event)
			p.Title = r["event_title"]
			p.Paragraphs = []string{r["event_intro"]}
			p.Rows = append(p.Rows, row{t.Labels["event"], data.Event})
			if data.People > 0 {
				p.Rows = append(p.Rows, row{t.Labels["people"], strconv.Itoa(int(data.People))})
			}
			p.Button = &button{r["event_button"], template.URL(site.open("events/" + strconv.FormatInt(data.EventID, 10)))}
		}
		p.Rows = append(p.Rows, t.payment(data)...)

	case PremiumEnding:
		if data.Until == nil {
			return Rendered{}, fmt.Errorf("mails: %s without its date", kind)
		}
		e, date := t.PremiumEnding, t.day(*data.Until)
		p.Subject = strings.ReplaceAll(e["subject"], "{date}", date)
		p.Preheader, p.Eyebrow, p.Title, p.After = e["preheader"], e["eyebrow"], e["title"], e["after"]
		p.Paragraphs = []string{strings.ReplaceAll(e["intro"], "{date}", date)}
		p.Button = &button{e["button"], template.URL(site.Page(language, "/premium"))}

	case Password:
		at := time.Now()
		if data.At != nil {
			at = *data.At
		}
		w := t.Password
		p.Subject, p.Preheader, p.Eyebrow, p.Title = w["subject"], w["preheader"], w["eyebrow"], w["title"]
		p.Paragraphs = []string{strings.ReplaceAll(w["intro"], "{date}", t.day(at)), w["after"]}
		p.Button = &button{w["button"], template.URL("mailto:" + site.Support)}

	default:
		return Rendered{}, fmt.Errorf("mails: unknown email %q", kind)
	}

	html, err := p.html()
	if err != nil {
		return Rendered{}, err
	}
	return Rendered{Subject: plain(p.Subject), HTML: inert(html), Text: plain(p.text())}, nil
}

func (p page) html() (string, error) {
	var out bytes.Buffer
	if err := layout.Execute(&out, p); err != nil {
		return "", err
	}
	return out.String(), nil
}

// text is the same email without HTML.
func (p page) text() string {
	var lines []string
	add := func(line string) {
		if line != "" {
			lines = append(lines, line, "")
		}
	}
	add(p.Title)
	add(p.Hello)
	for _, paragraph := range p.Paragraphs {
		add(paragraph)
	}
	for _, step := range p.Steps {
		add("• " + step.Title + "\n  " + step.Text + "\n  " + step.URL)
	}
	if len(p.List) > 0 {
		add(p.ListTitle + "\n• " + strings.Join(p.List, "\n• "))
	}
	if len(p.Rows) > 0 {
		rows := make([]string, len(p.Rows))
		for i, row := range p.Rows {
			rows[i] = row.Label + ": " + row.Value
		}
		add(strings.Join(rows, "\n"))
	}
	if p.Button != nil {
		add(p.Button.Label + "\n" + string(p.Button.URL))
	}
	add(p.After)
	if p.Ask != nil {
		add(p.Ask.Title + "\n" + p.Ask.Text + "\n" + p.Ask.Button.Label + "\n" + string(p.Ask.Button.URL))
	}
	add(p.Signoff + "\n" + p.Team)
	lines = append(lines, "—", p.Footer.Reason)
	return strings.Join(lines, "\n")
}

// ----- dates and amounts -----

// payment: the lines of a receipt, none without an amount.
func (t texts) payment(data Data) []row {
	if data.Amount == 0 {
		return nil
	}
	rows := []row{{t.Labels["amount"], t.money(data.Amount, data.Currency)}}
	if data.At != nil {
		rows = append(rows, row{t.Labels["date"], t.day(*data.At)})
	}
	if data.Reference != "" {
		rows = append(rows, row{t.Labels["reference"], data.Reference})
	}
	return rows
}

func (t texts) day(at time.Time) string {
	at = at.In(zone)
	return strings.NewReplacer(
		"{d}", strconv.Itoa(at.Day()),
		"{month}", t.Months[at.Month()-1],
		"{m}", strconv.Itoa(int(at.Month())),
		"{y}", strconv.Itoa(at.Year()),
	).Replace(t.Date)
}

// money: 12000 XAF → « 12 000 FCFA ».
func (t texts) money(amount int64, currency string) string {
	digits := strconv.FormatInt(amount, 10)
	var grouped strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			grouped.WriteString(t.Thousands)
		}
		grouped.WriteRune(digit)
	}
	if currency == "XAF" || currency == "XOF" {
		currency = "FCFA"
	}
	return grouped.String() + "\u00a0" + currency
}

// ----- what Brevo must not read -----

// Brevo fills in what is between {{ }} and {% %}: a first name or a title
// that holds some would be read as an order. inert writes them so that they
// show as they are and mean nothing.
var (
	inertHTML = strings.NewReplacer("{{", "&#123;&#123;", "{%", "&#123;%", "{#", "&#123;#")
	inertText = strings.NewReplacer("{{", "{ {", "{%", "{ %", "{#", "{ #")
)

func inert(html string) string { return inertHTML.Replace(html) }

func plain(text string) string { return inertText.Replace(text) }
