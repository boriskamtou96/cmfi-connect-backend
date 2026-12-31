package mails

import (
	"html"
	"html/template"
	"regexp"
	"strings"
)

// Campaign is what an admin wrote. The text is plain, with a few marks:
// an empty line between paragraphs, « ## » before a subtitle, « - » before
// the lines of a list, **bold**, {prenom} for the first name; the web
// addresses become links.
type Campaign struct {
	Subject     string
	Preview     string
	Title       string
	Body        string
	ButtonLabel string
	ButtonURL   string
	Image       string
	Language    string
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
	p := newPage(site, language)
	p.Subject, p.Preheader = withName(campaign.Subject), withName(campaign.Preview)
	p.Title, p.Image = withName(campaign.Title), campaign.Image
	p.Body = bodyHTML(withName(campaign.Body))
	if campaign.ButtonLabel != "" && campaign.ButtonURL != "" {
		p.Button = &button{withName(campaign.ButtonLabel), template.URL(campaign.ButtonURL)}
	}
	p.Footer.Reason = t.Common["campaign_reason"]
	p.Footer.Unsubscribe, p.Footer.UnsubscribeURL = t.Common["unsubscribe"], template.URL(unsubscribe)

	page, err := p.html()
	if err != nil {
		return Rendered{}, err
	}
	rendered := Rendered{Subject: plain(p.Subject), HTML: inert(page), Text: plain(withName(campaign.Title + "\n\n" + campaign.Body))}
	if reader.Merge {
		marks := strings.NewReplacer(nameMark, brevoName, unsubscribeMark, brevoUnsubscribe)
		rendered.Subject, rendered.HTML = marks.Replace(rendered.Subject), marks.Replace(rendered.HTML)
	}
	return rendered, nil
}

const (
	paragraphStyle = "margin:0 0 18px;"
	subtitleStyle  = "margin:28px 0 10px;font-family:Lora,Georgia,'Times New Roman',serif;font-size:21px;line-height:28px;font-weight:600;"
	listStyle      = "margin:0 0 18px;padding-inline-start:22px;"
	linkStyle      = "color:#0A5EA8;"
)

var (
	boldMark = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	webMark  = regexp.MustCompile(`https?://[^\s<>"']+[^\s<>"'.,;:!?)\]»]`)
	blank    = regexp.MustCompile(`\n[ \t]*\n+`)
)

// bodyHTML: the text of an admin in HTML. Escaped first: nothing they type
// is HTML.
func bodyHTML(text string) template.HTML {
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
				out.WriteString(`<ul style="` + listStyle + `"><li style="margin:0 0 6px;">` +
					strings.Join(items, `</li><li style="margin:0 0 6px;">`) + "</li></ul>\n")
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
				out.WriteString(`<h2 class="ink" style="` + subtitleStyle + `">` + inline(line[3:]) + "</h2>\n")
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

func inline(text string) string {
	var out strings.Builder
	// the addresses first, on the text as typed: an escaped & is part of them
	last := 0
	for _, at := range webMark.FindAllStringIndex(text, -1) {
		out.WriteString(bold(text[last:at[0]]))
		address := html.EscapeString(text[at[0]:at[1]])
		out.WriteString(`<a class="link" href="` + address + `" style="` + linkStyle + `">` + address + "</a>")
		last = at[1]
	}
	out.WriteString(bold(text[last:]))
	return out.String()
}

func bold(text string) string {
	return boldMark.ReplaceAllString(html.EscapeString(text), "<strong>$1</strong>")
}
