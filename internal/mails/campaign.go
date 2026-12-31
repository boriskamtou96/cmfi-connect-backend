package mails

import (
	"cmp"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The models of a campaign.
const (
	// Letter: a title, a text, an image, a button
	Letter = "letter"
	// EventNews: the same, about an event, whose dates and program are added
	EventNews = "event"
	// News: the same, then teachings to listen to and events to come
	News = "news"
)

// Templates: the models of a campaign.
var Templates = []string{Letter, EventNews, News}

// What a campaign can hold.
const (
	MaxTeachings = 2
	MaxEvents    = 3
	maxSessions  = 12
	// a text over it isn't centered
	shortText = 400
)

// Campaign is what an admin wrote. The text is plain, with a few marks:
// an empty line between paragraphs, « ## » before a subtitle, « - » before
// the lines of a list, **bold**, {prenom} for the first name; the web
// addresses become links.
type Campaign struct {
	// one of [Templates]
	Template string
	// the event of [EventNews] (nil: deleted meanwhile, the text goes alone)
	Event *Event
	// what [News] shows
	Teachings []Teaching
	Events    []Event

	Subject     string
	Preview     string
	Title       string
	Body        string
	ButtonLabel string
	ButtonURL   string
	Image       string
	Language    string
}

// Teaching is a teaching to listen to; [Cover]: the address of its picture,
// "" without one.
type Teaching struct {
	Title, Speaker string
	Minutes        int
	Cover          string
}

// Reader: who a campaign is written for. [Merge] is the real sending, where
// Brevo puts each member's first name and their link to leave; otherwise (the
// preview, a test) they are given.
type Reader struct {
	Merge          bool
	FirstName      string
	UnsubscribeURL string
}

// In a campaign, these are put in the page like any text, then replaced by
// Brevo's own marks once everything else is made inert.
const (
	nameMark        = "cmfi-mark-first-name"
	unsubscribeMark = "https://cmfi-mark.invalid/unsubscribe"
	// brevoName: the attribute brevo.FirstName of each contact
	brevoName        = "{{ contact.CMFI_PRENOM }}"
	brevoUnsubscribe = "{{ unsubscribe }}"
)

// FirstNameMark is what an admin types for the first name.
const FirstNameMark = "{prenom}"

// RenderCampaign writes [campaign] for [reader].
func RenderCampaign(site Site, campaign Campaign, reader Reader) (Rendered, error) {
	name, unsubscribe := reader.FirstName, reader.UnsubscribeURL
	if reader.Merge {
		name, unsubscribe = nameMark, unsubscribeMark
	}
	withName := func(text string) string { return strings.ReplaceAll(text, FirstNameMark, name) }

	language := LanguageOf(campaign.Language)
	t := allTexts[language]
	p := newPage(site, language, campaign.Template)
	p.Subject, p.Preheader = withName(campaign.Subject), withName(campaign.Preview)
	p.Title, p.Image, p.typed = withName(campaign.Title), campaign.Image, withoutMarks(withName(campaign.Body))
	p.Body = bodyHTML(withName(campaign.Body), campaign.Template == News)
	label, address := withName(campaign.ButtonLabel), campaign.ButtonURL
	p.Footer.Reason = t.Common["campaign_reason"]
	p.Footer.Unsubscribe, p.Footer.UnsubscribeURL = t.Common["unsubscribe"], template.URL(unsubscribe)

	switch campaign.Template {
	case EventNews:
		p.Side = t.Campaign["event"]
		p.Verse = t.verse("together", "verse-gold.jpg")
		p.Short = utf8.RuneCountInString(p.typed) <= shortText && !strings.Contains(string(p.Body), "<ul") && !strings.Contains(string(p.Body), "<h2")
		if event := campaign.Event; event != nil {
			p.addEvent(t, *event)
			label, address = cmp.Or(label, t.Receipt["event_button"]), cmp.Or(address, site.event(event.ID))
		}
	case News:
		p.Side = capital(t.write("month_year", time.Now().In(zone)))
		p.addNews(t, campaign.Teachings, campaign.Events)
	default:
		p.layout, p.Sunrise = Letter, true
	}
	if label != "" && address != "" {
		p.Button = &button{label, template.URL(address)}
	}

	page, err := p.html()
	if err != nil {
		return Rendered{}, err
	}
	rendered := Rendered{Subject: plain(p.Subject), HTML: inert(page), Text: plain(p.text())}
	if reader.Merge {
		marks := strings.NewReplacer(nameMark, brevoName, unsubscribeMark, brevoUnsubscribe)
		rendered = Rendered{Subject: marks.Replace(rendered.Subject), HTML: marks.Replace(rendered.HTML), Text: marks.Replace(rendered.Text)}
	}
	return rendered, nil
}

// addEvent: the dates, the place, the poster, the program and the verse of
// [event].
func (p *page) addEvent(t texts, event Event) {
	p.Title, p.Image = cmp.Or(p.Title, event.Title), cmp.Or(p.Image, event.Poster)
	p.When, p.Where = event.when(t), event.where(t)
	p.ProgramTitle = t.Campaign["program"]
	last := ""
	for _, session := range event.Sessions[:min(len(event.Sessions), maxSessions)] {
		said := item{Title: session.Title, Text: capital(t.list(t.at(session.StartsAt, session.EndsAt), session.Speaker, session.Place))}
		if day := session.StartsAt.Format(time.DateOnly); day != last {
			said.Day, said.Under, last = strconv.Itoa(session.StartsAt.Day()), t.weekday(session.StartsAt), day
		}
		p.Program = append(p.Program, said)
	}
	// the verse is typed whole (« … » Matthieu 7:7) or as a reference only
	const reference = 40
	switch theme, words := event.Theme, event.ThemeVerse; {
	case utf8.RuneCountInString(words) > reference:
		p.Verse.Text, p.Verse.Reference = words, theme
	case theme != "":
		p.Verse.Text, p.Verse.Reference = theme, words
	}
}

func (p *page) addNews(t texts, teachings []Teaching, events []Event) {
	site := p.look.site
	p.TeachingsTitle, p.Listen, p.ProgramTitle = t.Campaign["teachings"], t.Campaign["listen"], t.Campaign["events"]
	for i, told := range teachings[:min(len(teachings), MaxTeachings)] {
		length := ""
		if told.Minutes > 1 {
			length = strings.ReplaceAll(t.Campaign["minutes"], "{n}", strconv.Itoa(told.Minutes))
		}
		p.Teachings = append(p.Teachings, teaching{
			Title: told.Title, Text: t.list(told.Speaker, length),
			// the app has no link to a teaching yet: it only opens
			URL:   site.open(""),
			Image: cmp.Or(told.Cover, site.URL+"/email/"+[]string{"news-a.jpg", "news-b.jpg"}[i]),
		})
	}
	for _, event := range events[:min(len(events), MaxEvents)] {
		when := t.at(event.StartsAt, nil)
		if event.severalDays() {
			when = t.until(event.EndsAt)
			if event.City != "" {
				when = strings.ReplaceAll(t.Dates["until"], "{date}", t.write("weekday_day", event.EndsAt))
			}
		}
		p.Program = append(p.Program, item{
			Day: strconv.Itoa(event.StartsAt.Day()), Under: t.write("month", event.StartsAt),
			Title: event.Title, Text: capital(t.list(event.City, when)), URL: site.event(event.ID),
		})
	}
}

const (
	paragraphStyle = "margin:0 0 18px;"
	subtitleStyle  = "font-family:Lora,Georgia,'Times New Roman',serif;font-weight:600;"
	listStyle      = "margin:0 0 18px;padding-inline-start:22px;"
	itemOpening    = `<li style="margin:0 0 6px;">`
)

var (
	boldMark     = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	subtitleMark = regexp.MustCompile(`(?m)^[ \t]*## `)
	webMark      = regexp.MustCompile(`https?://[^\s<>"']+[^\s<>"'.,;:!?)\]»]`)
	blank        = regexp.MustCompile(`\n[ \t]*\n+`)
)

// bodyHTML: the text of an admin in HTML. Escaped first: nothing they type
// is HTML. [onGold]: on a band that stays gold at night, where the links are
// in ink and the subtitles are titles.
func bodyHTML(text string, onGold bool) template.HTML {
	subtitle, link := `<h2 class="ink" style="margin:%dpx 0 10px;font-size:23px;line-height:31px;`, `class="link" style="color:#0A5EA8;"`
	if onGold {
		subtitle, link = `<h2 class="h2" style="margin:%dpx 0 10px;font-size:32px;line-height:40px;`, `style="color:#0F1A2A;"`
	}
	inline := func(line string) string { return inline(line, link) }
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	var out strings.Builder
	for _, block := range blank.Split(text, -1) {
		var lines, items []string
		flushLines := func() {
			if len(lines) > 0 {
				out.WriteString(`<p style="` + paragraphStyle + `">` + strings.Join(lines, "<br>") + "</p>\n")
				lines = nil
			}
		}
		flushItems := func() {
			if len(items) > 0 {
				out.WriteString(`<ul style="` + listStyle + `">` + itemOpening + strings.Join(items, "</li>"+itemOpening) + "</li></ul>\n")
				items = nil
			}
		}
		for line := range strings.SplitSeq(block, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case line == "":
			case strings.HasPrefix(line, "## "):
				flushLines()
				flushItems()
				above := 28
				if out.Len() == 0 {
					above = 0
				}
				out.WriteString(fmt.Sprintf(subtitle, above) + subtitleStyle + `">` + inline(line[3:]) + "</h2>\n")
			case strings.HasPrefix(line, "- "), strings.HasPrefix(line, "• "):
				flushLines()
				_, item, _ := strings.Cut(line, " ")
				items = append(items, inline(item))
			default:
				flushItems()
				lines = append(lines, inline(line))
			}
		}
		flushLines()
		flushItems()
	}
	return template.HTML(out.String())
}

// withoutMarks: the text of an admin for the version without HTML.
func withoutMarks(text string) string {
	return subtitleMark.ReplaceAllString(boldMark.ReplaceAllString(text, "$1"), "")
}

func inline(text, link string) string {
	var out strings.Builder
	// the addresses first, on the text as typed: an escaped & is part of them
	last := 0
	for _, at := range webMark.FindAllStringIndex(text, -1) {
		out.WriteString(bold(text[last:at[0]]))
		address := html.EscapeString(text[at[0]:at[1]])
		out.WriteString(`<a href="` + address + `" ` + link + `>` + address + "</a>")
		last = at[1]
	}
	out.WriteString(bold(text[last:]))
	return out.String()
}

func bold(text string) string {
	return boldMark.ReplaceAllString(html.EscapeString(text), "<strong>$1</strong>")
}
