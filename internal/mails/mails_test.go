package mails

import (
	"os"
	"path/filepath"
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
	"event":          {Receipt, Data{EventID: 42, Event: "Croisade de Pâques", People: 3, Amount: 7500, Currency: "XAF", At: at(2026, 12, 31)}},
	"premium_ending": {PremiumEnding, Data{Until: at(2027, 1, 3)}},
	"password":       {Password, Data{At: at(2026, 12, 31)}},
}

func TestEveryEmailInEveryLanguage(t *testing.T) {
	for _, language := range Languages {
		for name, sample := range samples {
			member := Member{FirstName: "Grâce", Username: "grace.n", Language: language, NewsURL: "https://cmfi-connect.com/news?m=1"}
			mail, err := Render(site, sample.kind, member, sample.data)
			require.NoError(t, err, "%s %s", language, name)
			require.NotEmpty(t, mail.Subject)
			for _, text := range []string{mail.Subject, mail.HTML, mail.Text} {
				// a {date} or a missing text left in the email
				for _, left := range []string{"{name}", "{date}", "{event}", "{store}", "{month}", "{y}", "<no value>", "ZgotmplZ"} {
					require.NotContains(t, text, left, "%s %s", language, name)
				}
			}
			require.Contains(t, mail.HTML, "Grâce")
			require.Contains(t, mail.HTML, `lang="`+language+`"`)
			// Gmail cuts an email over 102 KB
			require.Less(t, len(mail.HTML), 100_000)
		}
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
	for _, text := range []string{"Premium · Annuel", "31 décembre 2027", "12 000\u00a0FCFA", "CMFI-8F2K"} {
		require.Contains(t, mail.HTML, text)
		require.Contains(t, mail.Text, text)
	}
	english, err := Render(site, Premium, Member{Language: "en"}, samples["premium"].data)
	require.NoError(t, err)
	require.Contains(t, english.HTML, "12,000\u00a0FCFA")
	require.Contains(t, english.HTML, "December 31, 2027")
	require.Contains(t, english.HTML, "Hello,")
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
	campaign.Body += "\n\n{{ contact.EMAIL }} {% raw %}"
	mail, err := RenderCampaign(site, campaign, Reader{Merge: true})
	require.NoError(t, err)
	require.Equal(t, "{{ contact.CMFI_PRENOM }}, on se retrouve à Pâques ?", mail.Subject)
	require.Contains(t, mail.HTML, "Bonjour {{ contact.CMFI_PRENOM }},")
	require.Contains(t, mail.HTML, `href="{{ unsubscribe }}"`)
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
	for _, language := range Languages {
		for name, sample := range samples {
			mail, err := Render(local, sample.kind, Member{FirstName: "Grâce", Username: "grace.n", Language: language, NewsURL: local.URL + "/news"}, sample.data)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(folder, language+"-"+name+".html"), []byte(mail.HTML), 0o644))
		}
	}
	mail, err := RenderCampaign(local, letter, Reader{FirstName: "Grâce", UnsubscribeURL: "#"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(folder, "fr-campaign.html"), []byte(mail.HTML), 0o644))
}
