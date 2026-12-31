package mails

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var site = Site{URL: "https://cmfi-connect.com", Support: "contact@cmfi-connect.com"}

func at(year int, month time.Month, day int) *time.Time {
	date := time.Date(year, month, day, 9, 0, 0, 0, time.UTC)
	return &date
}

var yaounde = time.FixedZone("WAT", 3600)

func hour(day, hour, minute int) time.Time {
	return time.Date(2027, 3, day, hour, minute, 0, 0, yaounde)
}

func ending(day, h, minute int) *time.Time {
	end := hour(day, h, minute)
	return &end
}

// easter: three days, with a program.
func easter() *Event {
	return &Event{
		ID: 42, Title: "Croisade de Pâques", StartsAt: hour(26, 16, 0), EndsAt: hour(28, 13, 0), Venue: "Palais des sports", City: "Yaoundé",
		Sessions: []Session{
			{StartsAt: hour(26, 16, 0), Title: "Ouverture et louange", Place: "Grande salle"},
			{StartsAt: hour(27, 9, 0), EndsAt: ending(27, 12, 30), Title: "Enseignements et prière", Speaker: "Paul Mbarga"},
			{StartsAt: hour(27, 15, 0), Title: "Ateliers des familles"},
			{StartsAt: hour(28, 9, 0), Title: "Culte de Pâques"},
		},
	}
}

func families() Event {
	return Event{ID: 43, Title: "Journée des familles", StartsAt: hour(14, 10, 0), EndsAt: hour(14, 17, 0), City: "Douala"}
}

// samples: each automatic email, in each of its forms.
var samples = map[string]struct {
	kind string
	data Data
}{
	"welcome":        {Welcome, Data{}},
	"premium":        {Premium, Data{Plan: "yearly", Until: at(2027, 12, 31), Amount: 12000, Currency: "XAF", Reference: "CMFI-8F2K", At: at(2026, 12, 31)}},
	"premium_life":   {Premium, Data{Plan: "lifetime", Amount: 50000, Currency: "XAF", At: at(2026, 12, 31)}},
	"premium_store":  {Premium, Data{Plan: "monthly", Until: at(2027, 1, 31), Store: "Google Play"}},
	"premium_trial":  {Premium, Data{Plan: "yearly", Until: at(2027, 1, 31), Trial: true, Store: "App Store"}},
	"premium_renew":  {Premium, Data{Plan: "monthly", Until: at(2027, 1, 31), Renewal: true, Amount: 1500, Currency: "XAF"}},
	"donation":       {Receipt, Data{Amount: 5000, Currency: "XAF", Reference: "CMFI-9A", At: at(2026, 12, 31)}},
	"event":          {Receipt, Data{EventID: 42, Event: "Croisade de Pâques", People: 3, Amount: 7500, Currency: "XAF", At: at(2026, 12, 31), Ticket: easter()}},
	"event_deleted":  {Receipt, Data{EventID: 42, Event: "Croisade de Pâques", People: 1, Amount: 7500, Currency: "XAF"}},
	"premium_ending": {PremiumEnding, Data{Until: at(2027, 1, 3)}},
	"password":       {Password, Data{At: at(2026, 12, 31)}},
}

func TestEveryEmailInEveryLanguage(t *testing.T) {
	for _, language := range Languages {
		for name, sample := range samples {
			member := Member{FirstName: "Grâce", LastName: "Ndongo", Username: "grace.n", Language: language, NewsURL: "https://cmfi-connect.com/news?m=1"}
			mail, err := Render(site, sample.kind, member, sample.data)
			require.NoError(t, err, "%s %s", language, name)
			require.NotEmpty(t, mail.Subject)
			require.Contains(t, mail.HTML, "Grâce")
			requireWhole(t, language, mail)
		}
		for name, campaign := range campaigns() {
			campaign.Language = language
			mail, err := RenderCampaign(site, campaign, Reader{FirstName: "Grâce", UnsubscribeURL: "https://cmfi-connect.com/news"})
			require.NoError(t, err, "%s %s", language, name)
			require.Contains(t, mail.HTML, "Grâce")
			requireWhole(t, language, mail)
		}
	}
}

// leftover: a {date}, a missing text, something the templates refused.
var leftover = regexp.MustCompile(`\{[a-z_0-9]+\}|<no value>|ZgotmplZ|%!|\(MISSING\)`)

func requireWhole(t *testing.T, language string, mail Rendered) {
	t.Helper()
	style := regexp.MustCompile(`(?s)<style>.*</style>`)
	for _, text := range []string{mail.Subject, style.ReplaceAllString(mail.HTML, ""), mail.Text} {
		require.Empty(t, leftover.FindAllString(text, -1), "%s", language)
	}
	require.NotContains(t, mail.HTML, "ZgotmplZ")
	// the marks of the golden words
	require.NotContains(t, mail.Text, "*", language)
	require.NotContains(t, style.ReplaceAllString(mail.HTML, ""), "*", language)
	require.Contains(t, mail.HTML, `lang="`+language+`"`)
	// Gmail cuts an email over 102 KB
	require.Less(t, len(mail.HTML), 100_000)
	// the pictures are on the site, a phone of each language in the welcome
	for _, picture := range regexp.MustCompile(`/email/([^"')]+)`).FindAllStringSubmatch(mail.HTML, -1) {
		require.Contains(t, pictures(), picture[1])
	}
}

// pictures: the files of public/email of the site.
func pictures() []string {
	names := strings.Fields(`mark-light.png mark-blue.png welcome-hero.jpg verse.jpg verse-gold.jpg premium-hero.jpg premium-widget.jpg
		premium-year.jpg premium-goals.jpg premium-audio.jpg gift-hero.jpg event-photo.jpg ticket-photo.jpg news-lead.jpg news-a.jpg news-b.jpg
		letter.jpg footer.jpg`)
	for _, language := range Languages {
		for _, screen := range []string{"report", "prayer", "bible"} {
			names = append(names, "step-"+screen+"-"+language+".jpg")
		}
	}
	return names
}

// campaigns: each model, with and without what it can hold.
func campaigns() map[string]Campaign {
	event, news := letter, letter
	event.Template, event.Event = EventNews, easter()
	event.Title, event.ButtonLabel, event.ButtonURL = "", "", ""
	event.Body = "Bonjour {prenom},\n\nTrois jours ensemble pour chercher Dieu, le louer et entendre sa Parole. Viens avec ta famille, et invite un ami."
	deleted := event
	deleted.Event, deleted.Title = nil, "Croisade de Pâques"
	poster := event
	poster.Image = "https://media.cmfi-connect.com/affiche.jpg"
	news.Template, news.Title = News, "Les nouvelles de mars"
	news.Body = "## Un mois pour prier en famille\n\nBonjour {prenom}, tout le mois, une retraite de 15 minutes à vivre ensemble : https://cmfi-connect.com/open"
	news.Teachings = []Teaching{{Title: "Prier quand le cœur est lourd", Speaker: "Paul Mbarga", Minutes: 42}, {Title: "Lire la Bible avec ses enfants", Minutes: 28}}
	news.Events = []Event{families(), *easter()}
	bare := news
	bare.Teachings, bare.Events = nil, nil
	return map[string]Campaign{
		"letter": letter, "campaign_event": event, "campaign_event_deleted": deleted, "campaign_event_poster": poster,
		"campaign_news": news, "campaign_news_bare": bare,
	}
}

func TestLanguagesOfAnEmail(t *testing.T) {
	for given, want := range map[string]string{"fr-CM": "fr", "EN": "en", "zh-Hant": "zh", "pt_BR": "fr", "": "fr"} {
		require.Equal(t, want, LanguageOf(given), given)
	}
	arabic, err := Render(site, Welcome, Member{Language: "ar"}, Data{})
	require.NoError(t, err)
	require.Contains(t, arabic.HTML, `dir="rtl"`)
	require.Contains(t, arabic.HTML, `href="https://cmfi-connect.com/ar/support"`)
}

func TestAReceiptSaysThePayment(t *testing.T) {
	mail, err := Render(site, Premium, Member{FirstName: "Grâce", Language: "fr"}, samples["premium"].data)
	require.NoError(t, err)
	for _, text := range []string{"Annuel, actif jusqu'au", "31 décembre 2027", "12 000\u00a0FCFA", "CMFI-8F2K"} {
		require.Contains(t, html.UnescapeString(mail.HTML), text)
		require.Contains(t, mail.Text, text)
	}
	english, err := Render(site, Premium, Member{Language: "en"}, samples["premium"].data)
	require.NoError(t, err)
	require.Contains(t, english.HTML, "12,000\u00a0FCFA")
	require.Contains(t, english.HTML, "December 31, 2027")
	require.Contains(t, english.HTML, "Hello,")
}

func TestATicketSaysWhenAndWhere(t *testing.T) {
	member := Member{FirstName: "Grâce", LastName: "Ndongo", Language: "fr"}
	data := samples["event"].data
	// the name it was paid under: the event has another one since
	data.Event = "Croisade"
	mail, err := Render(site, Receipt, member, data)
	require.NoError(t, err)
	require.Equal(t, "Ton inscription est confirmée : Croisade de Pâques", mail.Subject)
	for _, text := range []string{
		"26", "mars 2027", "Jusqu'au dimanche 28 mars", "Vendredi, 16 h", "Palais des sports, Yaoundé", "Grâce Ndongo", "7 500\u00a0FCFA",
		"https://cmfi-connect.com/open?to=events%2F42",
	} {
		require.Contains(t, html.UnescapeString(mail.HTML), text)
		require.Contains(t, mail.Text, text)
	}
	// deleted before the receipt left
	mail, err = Render(site, Receipt, member, samples["event_deleted"].data)
	require.NoError(t, err)
	require.Contains(t, mail.HTML, "Croisade de Pâques")
	require.NotContains(t, mail.HTML, "Lieu")
	require.NotContains(t, mail.HTML, "Début")
}

func TestTheDatesOfAnEvent(t *testing.T) {
	month := func(from, to time.Time) Event { return Event{StartsAt: from, EndsAt: to} }
	oneDay := month(hour(26, 16, 0), hour(26, 18, 30))
	oneNight := month(hour(26, 22, 0), hour(27, 5, 0))
	months := month(time.Date(2027, 3, 30, 9, 0, 0, 0, yaounde), time.Date(2027, 4, 2, 12, 0, 0, 0, yaounde))
	years := month(time.Date(2026, 12, 30, 9, 30, 0, 0, yaounde), time.Date(2027, 1, 1, 12, 0, 0, 0, yaounde))
	for language, want := range map[string][]string{
		"fr": {"Vendredi 26 mars 2027, à 16 h", "Vendredi 26 mars 2027, à 22 h", "Du 26 au 28 mars 2027", "Du 30 mars au 2 avril 2027", "Du 30 décembre 2026 au 1er janvier 2027"},
		"en": {"Friday, March 26, 2027, 4 PM", "Friday, March 26, 2027, 10 PM", "March 26 to 28, 2027", "March 30 to April 2, 2027", "December 30, 2026 to January 1, 2027"},
		"de": {"Freitag, 26. März 2027, um 16 Uhr", "Freitag, 26. März 2027, um 22 Uhr", "Vom 26. bis 28. März 2027", "Vom 30. März bis 2. April 2027", "Vom 30. Dezember 2026 bis 1. Januar 2027"},
		"es": {"Viernes 26 de marzo de 2027, 16:00", "Viernes 26 de marzo de 2027, 22:00", "Del 26 al 28 de marzo de 2027", "Del 30 de marzo al 2 de abril de 2027", "Del 30 de diciembre de 2026 al 1 de enero de 2027"},
		"zh": {"2027年3月26日星期五，16:00", "2027年3月26日星期五，22:00", "2027年3月26日至28日", "2027年3月30日至4月2日", "2026年12月30日至2027年1月1日"},
	} {
		for i, event := range []Event{oneDay, oneNight, *easter(), months, years} {
			require.Equal(t, want[i], event.when(allTexts[language]), language)
		}
	}
	require.Equal(t, "De 9 h 30 à 12 h", capital(allTexts["fr"].at(years.StartsAt, &years.EndsAt)))
	require.Equal(t, "12:05 AM", allTexts["en"].hour(hour(26, 0, 5)))
	require.Equal(t, "12 PM", allTexts["en"].hour(hour(26, 12, 0)))
	// the place is said once
	require.Equal(t, "Palais de Yaoundé", Event{Venue: "Palais de Yaoundé", City: "Yaoundé"}.where(allTexts["fr"]))
}

func TestAnEventCampaignFillsItself(t *testing.T) {
	render := func(campaign Campaign) string {
		mail, err := RenderCampaign(site, campaign, Reader{FirstName: "Grâce", UnsubscribeURL: "https://cmfi-connect.com/news"})
		require.NoError(t, err)
		return html.UnescapeString(mail.HTML)
	}
	campaign := campaigns()["campaign_event"]
	page := render(campaign)
	for _, part := range []string{
		">Croisade de Pâques</h1>", "Du 26 au 28 mars 2027<br>Palais des sports, Yaoundé", "/email/event-photo.jpg", "Voir l'évènement",
		"events%2F42", ">Au programme</h2>", "De 9 h à 12 h 30, Paul Mbarga", "À 16 h, Grande salle", "Psaume 133:1",
	} {
		require.Contains(t, page, part)
	}
	// two moments on Saturday, its date once
	require.Equal(t, 1, strings.Count(page, ">samedi</p>"))

	// the poster, unless the admin chose an image; the verse of the event
	campaign.Event.Poster, campaign.Event.Theme, campaign.Event.ThemeVerse = "https://media.cmfi-connect.com/p.jpg", "La résurrection et la vie", "Jean 11:25"
	page = render(campaign)
	require.Contains(t, page, `src="https://media.cmfi-connect.com/p.jpg"`)
	require.NotContains(t, page, "event-photo.jpg")
	require.Contains(t, page, "Jean 11:25")
	require.NotContains(t, page, "Psaume")
	campaign.Image, campaign.ButtonLabel = "https://media.cmfi-connect.com/mine.jpg", "Je viens"
	page = render(campaign)
	require.Contains(t, page, "mine.jpg")
	require.NotContains(t, page, "p.jpg")
	require.Contains(t, page, "Je viens")

	// the event was deleted: the text goes, with nothing false around it
	page = render(campaigns()["campaign_event_deleted"])
	require.Contains(t, page, "Trois jours ensemble")
	require.NotContains(t, page, "Au programme")
	require.NotContains(t, page, "Voir l'évènement")
}

func TestTheNewsShowTeachingsAndEvents(t *testing.T) {
	mail, err := RenderCampaign(site, campaigns()["campaign_news"], Reader{FirstName: "Grâce", UnsubscribeURL: "https://cmfi-connect.com/news"})
	require.NoError(t, err)
	page := html.UnescapeString(mail.HTML)
	for _, part := range []string{
		"Un mois pour prier en famille</h2>", "Paul Mbarga, 42 minutes", ">28 minutes</p>", "news-a.jpg", "news-b.jpg",
		"Douala, à 10 h", "Yaoundé, jusqu'au dimanche 28 mars", "events%2F43",
		// on gold, at night too, a link stays in ink
		`<a href="https://cmfi-connect.com/open" style="color:#0F1A2A;">`,
	} {
		require.Contains(t, page, part)
	}
	bare, err := RenderCampaign(site, campaigns()["campaign_news_bare"], Reader{})
	require.NoError(t, err)
	require.NotContains(t, bare.HTML, "À écouter")
	require.NotContains(t, bare.HTML, "À vivre ensemble")
}

func TestWhatAMemberTypedIsOnlyText(t *testing.T) {
	member := Member{FirstName: `<b>{{ contact.EMAIL }}</b>{% if x %}`, Language: "fr"}
	mail, err := Render(site, Welcome, member, Data{})
	require.NoError(t, err)
	for _, text := range []string{mail.Subject, mail.HTML, mail.Text} {
		require.NotContains(t, text, "{{")
		require.NotContains(t, text, "{%")
	}
	require.NotContains(t, mail.HTML, "<b>")
	require.Contains(t, mail.HTML, "&#123;&#123; contact.EMAIL }}")
}

func TestTheNewsAreOnlyAskedOnce(t *testing.T) {
	asked, err := Render(site, Welcome, Member{Language: "fr", NewsURL: "https://cmfi-connect.com/news?m=12&k=abc"}, Data{})
	require.NoError(t, err)
	require.Contains(t, asked.HTML, `href="https://cmfi-connect.com/news?m=12&amp;k=abc"`)
	already, err := Render(site, Welcome, Member{Language: "fr"}, Data{})
	require.NoError(t, err)
	require.NotContains(t, already.HTML, "nos nouvelles")
}

var letter = Campaign{
	Subject: "{prenom}, on se retrouve à Pâques ?", Preview: "Trois jours ensemble", Title: "La croisade de Pâques",
	Body: "Bonjour {prenom},\n\nNous serons **trois jours** ensemble.\nViens !\n\n## Au programme\n- Louange & prière\n- Un <script>\n\n" +
		"Tout est sur https://cmfi-connect.com/events?a=1&b=2.",
	ButtonLabel: "Je m'inscris", ButtonURL: "https://cmfi-connect.com/open?to=events/42", Language: "fr",
}

func TestACampaignInHTML(t *testing.T) {
	mail, err := RenderCampaign(site, letter, Reader{FirstName: "Grâce", UnsubscribeURL: "https://cmfi-connect.com/news"})
	require.NoError(t, err)
	require.Equal(t, "Grâce, on se retrouve à Pâques ?", mail.Subject)
	for _, part := range []string{
		"Bonjour Grâce,</p>", "<strong>trois jours</strong> ensemble.<br>Viens !", ">Au programme</h2>",
		"Louange &amp; prière</li>", "Un &lt;script&gt;", `href="https://cmfi-connect.com/events?a=1&amp;b=2"`, "b=2</a>.",
		"Je m&#39;inscris", "Ne plus recevoir les nouvelles", `href="https://cmfi-connect.com/news"`,
	} {
		require.Contains(t, mail.HTML, part)
	}
}

func TestACampaignForBrevo(t *testing.T) {
	campaign := letter
	campaign.Title = "Les *étoiles* restent"
	campaign.Body += "\n\n{{ contact.EMAIL }} {% raw %}"
	mail, err := RenderCampaign(site, campaign, Reader{Merge: true})
	require.NoError(t, err)
	require.Equal(t, "{{ contact.CMFI_PRENOM }}, on se retrouve à Pâques ?", mail.Subject)
	require.Contains(t, mail.HTML, "Bonjour {{ contact.CMFI_PRENOM }},")
	require.Contains(t, mail.HTML, `href="{{ unsubscribe }}"`)
	require.Contains(t, mail.HTML, "Les *étoiles* restent")
	// only our own marks speak to Brevo
	left := strings.NewReplacer("{{ contact.CMFI_PRENOM }}", "", "{{ unsubscribe }}", "").Replace(mail.HTML)
	require.NotContains(t, left, "{{")
	require.NotContains(t, left, "{%")
	require.NotContains(t, mail.HTML, "cmfi-mark")
}

// TestWritePreviews writes the emails in $MAILS_PREVIEW, to look at them:
// MAILS_PREVIEW=/tmp/mails go test ./internal/mails -run Previews
func TestWritePreviews(t *testing.T) {
	folder := os.Getenv("MAILS_PREVIEW")
	if folder == "" {
		t.Skip("MAILS_PREVIEW is not set")
	}
	local := Site{URL: os.Getenv("MAILS_PREVIEW_SITE"), Support: site.Support}
	if local.URL == "" {
		local.URL = site.URL
	}
	write := func(name string, mail Rendered, err error) {
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(folder, name+".html"), []byte(mail.HTML), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(folder, name+".txt"), []byte(mail.Subject+"\n\n"+mail.Text), 0o644))
	}
	for _, language := range Languages {
		for name, sample := range samples {
			mail, err := Render(local, sample.kind, Member{FirstName: "Grâce", LastName: "Ndongo", Username: "grace.n", Language: language, NewsURL: local.URL + "/news"}, sample.data)
			write(language+"-"+name, mail, err)
		}
		for name, campaign := range campaigns() {
			campaign.Language = language
			mail, err := RenderCampaign(local, campaign, Reader{FirstName: "Grâce", UnsubscribeURL: "#"})
			write(language+"-"+name, mail, err)
		}
	}
}
