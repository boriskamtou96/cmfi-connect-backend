// Package mails writes the emails of CMFI Connect: the automatic ones
// (welcome, Premium, receipts…) in the 7 languages of the app, and the
// campaigns of the admins. « Nuit et or », like the app, on wide bands of
// color: a page for each kind (layouts/), made of the same pieces
// (layouts/frame.html). Tables and inline styles, because Outlook and Gmail
// read little else.
package mails

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

//go:embed texts/*.json
var textFiles embed.FS

//go:embed layouts/*.html
var layoutFiles embed.FS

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
	// the event as it is when the email leaves (nil: deleted meanwhile), read
	// then and not kept in the queue
	Ticket *Event `json:"-"`
}

// Event is an event of the community. Its times are in the zone of its place.
type Event struct {
	ID                int64
	Title             string
	Theme, ThemeVerse string
	StartsAt, EndsAt  time.Time
	Venue, City       string
	// the address of its poster, "" without one
	Poster   string
	Sessions []Session
}

// Session is a moment of the program; [EndsAt] is nil when it isn't said.
type Session struct {
	StartsAt              time.Time
	EndsAt                *time.Time
	Title, Speaker, Place string
}

// Member is who reads the email.
type Member struct {
	FirstName string
	LastName  string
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
	Weekdays  []string          `json:"weekdays"`
	Dates     map[string]string `json:"dates"`
	Comma     string            `json:"comma"`
	Thousands string            `json:"thousands"`
	Common    map[string]string `json:"common"`
	Labels    map[string]string `json:"labels"`
	Plans     map[string]string `json:"plans"`
	// a text and its reference; what is between two * is in gold, as in the
	// titles below
	Verses  map[string][2]string `json:"verses"`
	Welcome struct {
		Subject        string `json:"subject"`
		SubjectUnnamed string `json:"subject_unnamed"`
		Preheader      string `json:"preheader"`
		Title          string `json:"title"`
		Intro          string `json:"intro"`
		// a title, a sentence, the words of the link
		Steps      [][3]string `json:"steps"`
		NewsTitle  string      `json:"news_title"`
		NewsText   string      `json:"news_text"`
		NewsButton string      `json:"news_button"`
	} `json:"welcome"`
	Premium struct {
		Subject        string      `json:"subject"`
		SubjectRenewed string      `json:"subject_renewed"`
		SubjectTrial   string      `json:"subject_trial"`
		Preheader      string      `json:"preheader"`
		PreheaderTrial string      `json:"preheader_trial"`
		Title          string      `json:"title"`
		TitleRenewed   string      `json:"title_renewed"`
		TitleTrial     string      `json:"title_trial"`
		Intro          string      `json:"intro"`
		IntroTrial     string      `json:"intro_trial"`
		Until          string      `json:"until"`
		UntilPlan      string      `json:"until_plan"`
		UntilTrial     string      `json:"until_trial"`
		BenefitsTitle  string      `json:"benefits_title"`
		Benefits       [][2]string `json:"benefits"`
		Store          string      `json:"store"`
	} `json:"premium"`
	Receipt       map[string]string `json:"receipt"`
	PremiumEnding map[string]string `json:"premium_ending"`
	Password      map[string]string `json:"password"`
	Campaign      map[string]string `json:"campaign"`
}

var (
	allTexts = loadTexts()
	// never executed itself: [page.html] draws with a copy that has the
	// functions of its language
	layouts = template.Must(template.New("").Funcs(look{}.funcs()).ParseFS(layoutFiles, "layouts/*.html"))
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

// The colors of the app.
const (
	night    = "#072D5A"
	deep     = "#061F40"
	blue     = "#0A5EA8"
	sky      = "#E2EEFA"
	violet   = "#744591"
	bordeaux = "#9A2E3D"
	ochre    = "#A85F1E"
	ink      = "#0F1A2A"
	white    = "#FFFFFF"
)

// page is what a layout draws; each one reads its own part of it.
type page struct {
	// the name of its layout
	layout             string
	look               look
	Subject, Preheader string
	// the color around the page
	Ground string
	// at the top, across from the brand
	Side  string
	Title string
	Hello string
	Intro string

	// a letter
	Paragraphs []string
	// Sunrise: the drawing at the top, unless there is an image
	Sunrise bool
	// a campaign: its text in HTML, the same as typed, and its picture
	Body  template.HTML
	typed string
	Image string
	// Short: a few sentences, that can be centered
	Short bool

	// the welcome
	Steps []step
	Verse verse
	Ask   *ask

	// Premium
	Card          card
	BenefitsTitle string
	Benefits      [][]benefit

	// a receipt
	EventTitle string
	Ticket     *ticket
	Facts      [][]row
	RowsTitle  string
	Rows       []row

	// the events and the teachings of a campaign
	When, Where    string
	ProgramTitle   string
	Program        []item
	TeachingsTitle string
	Teachings      []teaching
	Listen         string

	Button  *button
	After   string
	Signoff string
	Team    string
	Footer  footer
}

type step struct {
	Title, Text, Link, URL string
	Image, Color, Soft     string
}

type verse struct{ Image, Text, Reference string }

// card: the Premium card of the member. [Plan] introduces the date.
type card struct{ Name, Username, Plan, Until string }

type benefit struct{ Title, Text, Image, Color, Ink string }

// ticket: the date of the event, in large. [Until]: it lasts several days.
type ticket struct{ Day, Month, Until string }

type row struct{ Label, Value string }

// item: a moment of a program, or an event. [Day] is empty for the second
// moment of the same day; [Under]: what is under the day.
type item struct{ Day, Under, Title, Text, URL string }

type teaching struct{ Title, Text, Image, URL string }

type button struct {
	Label string
	URL   template.URL
}

// ask: the gold band of the welcome, where the member says yes to the news.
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

// event: the link of an event.
func (s Site) event(id int64) string { return s.open("events/" + strconv.FormatInt(id, 10)) }

func newPage(site Site, language, layout string) page {
	t := allTexts[language]
	return page{
		layout: layout, look: look{language: language, site: site}, Ground: sky,
		Signoff: t.Common["signoff"], Team: t.Common["team"],
		Footer: footer{
			Tagline: t.Common["tagline"], Reason: t.Common["reason"],
			Help: t.Common["help"], HelpURL: site.Page(language, "/support"),
			Privacy: t.Common["privacy"], PrivacyURL: site.Page(language, "/privacy"),
		},
	}
}

// Render writes the email [kind] for [member].
func Render(site Site, kind string, member Member, data Data) (Rendered, error) {
	language := LanguageOf(member.Language)
	t := allTexts[language]
	p := newPage(site, language, "letter")
	name := strings.TrimSpace(member.FirstName)
	fullName := strings.TrimSpace(name + " " + strings.TrimSpace(member.LastName))
	p.Hello = t.Common["hello_unnamed"]
	if name != "" {
		p.Hello = strings.ReplaceAll(t.Common["hello"], "{name}", name)
	}
	// a sentence that begins by greeting the member
	greeting := func(text string) string { return strings.ReplaceAll(text, "{hello}", p.Hello) }

	switch kind {
	case Welcome:
		w := t.Welcome
		p.layout = "welcome"
		p.Subject = w.SubjectUnnamed
		if name != "" {
			p.Subject = strings.ReplaceAll(w.Subject, "{name}", name)
		}
		p.Preheader, p.Title, p.Intro = w.Preheader, w.Title, w.Intro
		if member.Username != "" {
			p.Side = "@" + member.Username
		}
		p.Button = &button{t.Common["open_app"], template.URL(site.open(""))}
		for i, about := range []struct{ to, image, color, soft string }{
			{"reports/today", "step-report", blue, sky},
			{"prayer/retreat", "step-prayer", violet, "#EADFF1"},
			{"bible/JHN.1", "step-bible", bordeaux, "#F5DDE1"},
		} {
			words := w.Steps[i]
			p.Steps = append(p.Steps, step{
				Title: words[0], Text: words[1], Link: words[2], URL: site.open(about.to),
				Image: about.image + "-" + language + ".jpg", Color: about.color, Soft: about.soft,
			})
		}
		p.Verse = t.verse("lamp", "verse.jpg")
		if member.NewsURL != "" {
			p.Ask = &ask{w.NewsTitle, w.NewsText, button{w.NewsButton, template.URL(member.NewsURL)}}
		}

	case Premium:
		m := t.Premium
		p.layout, p.Ground, p.Side = "premium", deep, "Premium"
		p.Subject, p.Title, p.Preheader, p.Intro = m.Subject, m.Title, m.Preheader, m.Intro
		switch {
		case data.Trial:
			p.Subject, p.Title, p.Preheader, p.Intro = m.SubjectTrial, m.TitleTrial, m.PreheaderTrial, m.IntroTrial
		case data.Renewal:
			p.Subject, p.Title = m.SubjectRenewed, m.TitleRenewed
		}
		p.Intro = greeting(p.Intro)
		p.Card = card{Name: fullName, Until: t.Labels["lifetime"]}
		if member.Username != "" {
			p.Card.Username = "@" + member.Username
		}
		if data.Until != nil {
			p.Card.Until, p.Card.Plan = t.day(*data.Until), m.Until
			if plan := t.Plans[data.Plan]; data.Trial {
				p.Card.Plan = m.UntilTrial
			} else if plan != "" {
				p.Card.Plan = strings.ReplaceAll(m.UntilPlan, "{plan}", plan)
			}
		}
		p.Button = &button{t.Common["open_app"], template.URL(site.open(""))}
		if !data.Renewal {
			p.BenefitsTitle = m.BenefitsTitle
			tiles := make([]benefit, len(m.Benefits))
			for i, about := range []struct{ image, color, ink string }{
				{"premium-widget.jpg", sky, ink}, {"premium-year.jpg", "#C9913D", ink},
				{"premium-goals.jpg", night, white}, {"premium-audio.jpg", blue, white},
			} {
				tiles[i] = benefit{m.Benefits[i][0], m.Benefits[i][1], about.image, about.color, about.ink}
			}
			p.Benefits = [][]benefit{tiles[:2], tiles[2:]}
		}
		p.RowsTitle, p.Rows = t.Receipt["side"], t.payment(data, "amount", "date")
		if data.Store != "" {
			p.After = strings.ReplaceAll(m.Store, "{store}", data.Store)
		}

	case Receipt:
		r := t.Receipt
		p.Preheader = r["preheader"]
		if data.EventID == 0 {
			p.layout, p.Side = "donation", r["side"]
			p.Subject, p.Title, p.Intro = r["donation_subject"], r["donation_title"], greeting(r["donation_intro"])
			p.Verse = t.verse("giver", "")
			p.RowsTitle, p.Rows = r["side"], t.payment(data, "amount", "date")
			break
		}
		p.layout, p.Ground, p.Side = "ticket", ochre, r["ticket_side"]
		p.Title, p.Intro, p.EventTitle = r["event_title"], greeting(r["event_intro"]), data.Event
		var facts []row
		if event := data.Ticket; event != nil {
			p.EventTitle = event.Title
			p.Ticket = &ticket{Day: strconv.Itoa(event.StartsAt.Day()), Month: t.write("month_year", event.StartsAt)}
			if event.severalDays() {
				p.Ticket.Until = t.until(event.EndsAt)
			}
			facts = append(facts, row{t.Labels["starts"], capital(t.weekday(event.StartsAt) + t.Comma + t.hour(event.StartsAt))})
			if where := event.where(t); where != "" {
				facts = append(facts, row{t.Labels["place"], where})
			}
		}
		p.Subject = strings.ReplaceAll(r["event_subject"], "{event}", p.EventTitle)
		if fullName != "" {
			facts = append(facts, row{t.Labels["in_name_of"], fullName})
		}
		if data.People > 0 {
			facts = append(facts, row{t.Labels["people"], strconv.Itoa(int(data.People))})
		}
		for pair := range slices.Chunk(facts, 2) {
			p.Facts = append(p.Facts, pair)
		}
		p.Rows = t.payment(data, "paid", "paid_on")
		p.Button = &button{r["event_button"], template.URL(site.event(data.EventID))}

	case PremiumEnding:
		if data.Until == nil {
			return Rendered{}, fmt.Errorf("mails: %s without its date", kind)
		}
		e, date := t.PremiumEnding, t.day(*data.Until)
		p.Subject = strings.ReplaceAll(e["subject"], "{date}", date)
		p.Preheader, p.Title, p.After = e["preheader"], e["title"], e["after"]
		p.Paragraphs = []string{strings.ReplaceAll(e["intro"], "{date}", date)}
		p.Button = &button{e["button"], template.URL(site.Page(language, "/premium"))}

	case Password:
		at := time.Now()
		if data.At != nil {
			at = *data.At
		}
		w := t.Password
		p.Subject, p.Preheader, p.Title = w["subject"], w["preheader"], w["title"]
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

func (t texts) verse(name, image string) verse {
	return verse{Image: image, Text: t.Verses[name][0], Reference: t.Verses[name][1]}
}

func (p page) html() (string, error) {
	drawing, err := layouts.Clone()
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := drawing.Funcs(p.look.funcs()).ExecuteTemplate(&out, p.layout, p); err != nil {
		return "", err
	}
	return out.String(), nil
}

// text is the same email without HTML.
func (p page) text() string {
	var lines []string
	add := func(parts ...string) {
		parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
		if len(parts) > 0 {
			lines = append(lines, strings.Join(parts, "\n"), "")
		}
	}
	rows := func(rows []row) string {
		said := make([]string, len(rows))
		for i, row := range rows {
			said[i] = row.Label + ": " + row.Value
		}
		return strings.Join(said, "\n")
	}
	title := p.Title
	if p.typed == "" {
		title = ungold(title)
	}
	add(title)
	add(p.When, p.Where)
	switch p.layout {
	case "welcome", "letter":
		add(p.Hello)
	}
	add(p.Intro)
	for _, paragraph := range p.Paragraphs {
		add(paragraph)
	}
	add(p.typed)
	add(p.Card.Name, p.Card.Username, strings.TrimSpace(p.Card.Plan+" "+p.Card.Until))
	add(p.EventTitle)
	if p.Ticket != nil {
		add(p.Ticket.Day+" "+p.Ticket.Month, p.Ticket.Until)
	}
	add(rows(slices.Concat(p.Facts...)))
	if p.Button != nil {
		add(p.Button.Label, string(p.Button.URL))
	}
	for _, step := range p.Steps {
		add("• "+step.Title, "  "+step.Text, "  "+step.URL)
	}
	if len(p.Benefits) > 0 {
		add(p.BenefitsTitle)
	}
	for _, benefit := range slices.Concat(p.Benefits...) {
		add("• "+benefit.Title, "  "+benefit.Text)
	}
	if len(p.Teachings) > 0 {
		add(p.TeachingsTitle)
	}
	for _, teaching := range p.Teachings {
		add("• "+teaching.Title, "  "+teaching.Text, "  "+teaching.URL)
	}
	if len(p.Program) > 0 {
		add(p.ProgramTitle)
	}
	for _, item := range p.Program {
		add(strings.TrimSpace(item.Day+" "+item.Under), "• "+item.Title, item.Text, item.URL)
	}
	add(ungold(p.Verse.Text), p.Verse.Reference)
	add(rows(p.Rows))
	add(p.After)
	if p.Ask != nil {
		add(p.Ask.Title, p.Ask.Text, p.Ask.Button.Label, string(p.Ask.Button.URL))
	}
	add(p.Signoff, p.Team)
	lines = append(lines, "—", p.Footer.Reason)
	if p.Footer.Unsubscribe != "" {
		lines = append(lines, p.Footer.Unsubscribe+": "+string(p.Footer.UnsubscribeURL))
	}
	return strings.Join(lines, "\n")
}

// ----- what the layouts can ask -----

// look: what changes in a layout with the language and the site.
type look struct {
	language string
	site     Site
}

// tall: scripts whose signs above and below the letters need more room
// between the lines.
func (l look) tall() bool { return l.language == "ar" || l.language == "hi" }

func (l look) funcs() template.FuncMap {
	// the side a line begins at, and the other one: the email programs ignore
	// the logical "start" and "end" of CSS
	dir, start, end := "ltr", "left", "right"
	if l.language == "ar" {
		dir, start, end = "rtl", "right", "left"
	}
	return template.FuncMap{
		"lang":  func() string { return l.language },
		"dir":   func() string { return dir },
		"rtl":   func() bool { return dir == "rtl" },
		"start": func() string { return start },
		"end_":  func() string { return end },
		"tall":  l.tall,
		"site":  func() string { return l.site.URL },
		"img":   func(name string) string { return l.site.URL + "/email/" + name },
		"sans": func() template.CSS {
			return "font-family:Onest,-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;"
		},
		"serif":   func() template.CSS { return "font-family:Lora,Georgia,'Times New Roman',serif;font-weight:600;" },
		"big":     l.big,
		"long":    func(text string) bool { return columns(text) > longTitle },
		"columns": columns,
		"gold":    func(text string) template.HTML { return gold(text, "") },
		// the golden words on their own line
		"goldline": func(text string) template.HTML { return gold(text, `<br class="wide">`) },
		"dict":     dict,
	}
}

// Over so many columns, a title is written smaller.
const longTitle = 44

// columns: the width of a text, in letters; a Chinese character takes two.
func columns(text string) int {
	n := utf8.RuneCountInString(text)
	for _, letter := range text {
		if unicode.Is(unicode.Han, letter) {
			n++
		}
	}
	return n
}

// big: a title of [size] pixels, or less when it is long.
func (l look) big(text string, size int) template.CSS {
	switch n := columns(text); {
	case n > 2*longTitle:
		size = min(size, 30)
	case n > longTitle:
		size = min(size, 38)
	}
	height, spacing := 1.12, "letter-spacing:-0.5px;"
	switch {
	case l.tall():
		height, spacing = 1.4, ""
	case l.language == "zh":
		height, spacing = 1.25, ""
	}
	return template.CSS(fmt.Sprintf("font-size:%dpx;line-height:%dpx;%s", size, int(math.Round(float64(size)*height)), spacing))
}

// gold: a text of ours, with what is between two * in gold. [before] goes
// before it, unless the text begins there.
func gold(text, before string) template.HTML {
	escape := template.HTMLEscapeString
	start, rest, ok := strings.Cut(text, "*")
	golden, end, closed := strings.Cut(rest, "*")
	if !ok || !closed {
		return template.HTML(escape(text))
	}
	if start == "" {
		before = ""
	}
	return template.HTML(escape(start) + before + `<span style="color:#F6D27A;">` + escape(golden) + "</span>" + escape(end))
}

func ungold(text string) string { return strings.ReplaceAll(text, "*", "") }

// dict gives several values to a piece: dict "Name" value "Name" value…
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, errors.New("dict: a name without its value")
	}
	values := make(map[string]any, len(pairs)/2)
	for pair := range slices.Chunk(pairs, 2) {
		name, ok := pair[0].(string)
		if !ok {
			return nil, fmt.Errorf("dict: %v is not a name", pair[0])
		}
		values[name] = pair[1]
	}
	return values, nil
}

// ----- dates and amounts -----

// payment: the lines of a receipt, none without an amount. [amount] and
// [date]: how they are called there.
func (t texts) payment(data Data, amount, date string) []row {
	if data.Amount == 0 {
		return nil
	}
	rows := []row{{t.Labels[amount], t.money(data.Amount, data.Currency)}}
	if data.At != nil {
		rows = append(rows, row{t.Labels[date], t.day(*data.At)})
	}
	if data.Reference != "" {
		rows = append(rows, row{t.Labels["reference"], data.Reference})
	}
	return rows
}

// day: the date of a payment, of the end of a Premium…
func (t texts) day(at time.Time) string { return t.fill(t.Date, at.In(zone)) }

// write: [at], in its own zone, as the form [name] of texts/*.json says.
func (t texts) write(name string, at time.Time) string { return t.fill(t.Dates[name], at) }

func (t texts) fill(form string, at time.Time) string {
	day, half := strconv.Itoa(at.Day()), "AM"
	if at.Day() == 1 {
		day = t.Dates["first"]
	}
	if at.Hour() >= 12 {
		half = "PM"
	}
	return strings.NewReplacer(
		"{d}", day, "{weekday}", t.weekday(at),
		"{month}", t.Months[at.Month()-1], "{m}", strconv.Itoa(int(at.Month())), "{y}", strconv.Itoa(at.Year()),
		"{h}", strconv.Itoa(at.Hour()), "{h12}", strconv.Itoa((at.Hour()+11)%12+1),
		"{min}", fmt.Sprintf("%02d", at.Minute()), "{ampm}", half,
	).Replace(form)
}

func (t texts) weekday(at time.Time) string { return t.Weekdays[at.Weekday()] }

func (t texts) hour(at time.Time) string {
	if at.Minute() == 0 {
		return t.write("hour", at)
	}
	return t.write("hour_minutes", at)
}

// at: « À 16 h », or « De 16 h à 18 h 30 » with an end.
func (t texts) at(start time.Time, end *time.Time) string {
	if end == nil || !end.After(start) {
		return strings.ReplaceAll(t.Dates["at"], "{hour}", t.hour(start))
	}
	return strings.NewReplacer("{from}", t.hour(start), "{to}", t.hour(*end)).Replace(t.Dates["hours"])
}

// until: « Jusqu'au dimanche 28 mars ».
func (t texts) until(at time.Time) string {
	return capital(strings.ReplaceAll(t.Dates["until"], "{date}", t.write("weekday_day", at)))
}

func (t texts) list(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), t.Comma)
}

func capital(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}

// severalDays: a night of prayer that ends in the morning is one day.
func (e Event) severalDays() bool {
	return e.EndsAt.Format(time.DateOnly) != e.StartsAt.Format(time.DateOnly) && e.EndsAt.Sub(e.StartsAt) >= 14*time.Hour
}

// when: « Vendredi 26 mars 2027, à 16 h », « Du 26 au 28 mars 2027 », « Du
// 30 mars au 2 avril 2027 ».
func (e Event) when(t texts) string {
	from, to := e.StartsAt, e.EndsAt
	if !e.severalDays() {
		return capital(t.write("full", from) + t.Comma + t.at(from, nil))
	}
	if from.Year() == to.Year() && from.Month() == to.Month() {
		// the first day apart: the other fields are those of both
		last := strconv.Itoa(to.Day())
		return capital(t.fill(strings.ReplaceAll(t.Dates["same_month"], "{d2}", last), from))
	}
	first, last := t.fill(t.Date, from), t.fill(t.Date, to)
	if from.Year() == to.Year() {
		// the year once: at the end, or first where it comes first
		if strings.HasPrefix(t.Date, "{y}") {
			last = t.write("day_month", to)
		} else {
			first = t.write("day_month", from)
		}
	}
	return capital(strings.NewReplacer("{from}", first, "{to}", last).Replace(t.Dates["period"]))
}

func (e Event) where(t texts) string {
	if e.City != "" && strings.Contains(strings.ToLower(e.Venue), strings.ToLower(e.City)) {
		return e.Venue
	}
	return t.list(e.Venue, e.City)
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
