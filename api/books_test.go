package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/ztfbooks"
	"github.com/stretchr/testify/require"
)

// partnerBooks: a page of GET /partner/v1/books, as their guide writes it.
const partnerBooks = `{"items":[
 {"id":625,"slug":"the-way-of-life","title":"The Way of Life","language":"en","authors":[{"id":1,"name":"Zacharias Tanee Fomum","slug":"ztf"}],
  "cover":{"small":"s1","medium":"m1","large":"l1"},"ebook":{"currency":"EUR","free":false,"price":"4.99"},
  "links":{"page":"https://ztfbooks.com/books/the-way-of-life?utm_source=cmfi&utm_medium=partner_api"},
  "publishedAt":"2026-03-14T09:30:00Z","shortDescription":"The way…","updatedAt":"2026-12-20T16:05:12Z",
  "series":[{"id":12,"name":"The Christian Way","slug":"the-christian-way","volume":2}],"topics":[{"id":31,"name":"Prayer","nameFr":"Prière","slug":"prayer"}]},
 {"id":626,"slug":"le-chemin-de-la-vie","title":" Le chemin de la vie ","language":"fr","authors":[{"id":1,"name":"Zacharias Tanee Fomum","slug":"ztf"}],
  "cover":{"small":"s2","medium":"m2","large":"l2"},"ebook":{"currency":"EUR","free":true,"price":"0.00"},
  "links":{"page":"https://ztfbooks.com/books/le-chemin-de-la-vie?utm_source=cmfi&utm_medium=partner_api"},
  "publishedAt":"2026-04-14T09:30:00Z","shortDescription":"Le chemin…","updatedAt":"2026-12-20T16:05:12Z",
  "series":[],"topics":[{"id":31,"name":"Prayer","nameFr":"Prière","slug":"prayer"}]},
 {"id":627,"slug":null,"title":"The Way of Obedience","language":"en","authors":[],"cover":null,"ebook":{"free":true},"links":null,
  "publishedAt":null,"shortDescription":null,"updatedAt":null,
  "series":[{"id":12,"name":"The Christian Way","slug":"the-christian-way","volume":1}],"topics":[]}
],"page":1,"size":100,"totalItems":3,"totalPages":1}`

func newBooksRouter(t *testing.T) (http.Handler, string) {
	t.Helper()
	partner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answers := map[string]string{
			"/partner/v1/books":     partnerBooks,
			"/partner/v1/book-ids":  `{"ids":[625,626,627],"total":3}`,
			"/partner/v1/languages": `{"items":[{"tag":"en","name":"English","endonym":"English"},{"tag":"fr","name":"French","endonym":"français"}]}`,
			"/partner/v1/books/626": `{"id":626,"slug":"le-chemin-de-la-vie","title":"Le chemin de la vie","language":"fr","pageCount":212,
				"description":"Tout.\n\nLentement.","cover":{"small":"s2","medium":"m2","large":"l2"},"ebook":{"free":true,"price":"0.00"},
				"topics":[{"id":31,"name":"Prayer","nameFr":"Prière","slug":"prayer"}],
				"editions":[{"id":625,"language":"en","title":"The Way of Life","link":"x","slug":"the-way-of-life"},{"id":999,"language":"de","title":"Unbekannt"}]}`,
			"/partner/v1/authors": `{"items":[{"id":1,"slug":"ztf","name":"Zacharias Tanee Fomum"}],"totalPages":1}`,
			"/partner/v1/authors/1": `{"id":1,"slug":"ztf","name":"Zacharias Tanee Fomum","bio":"A scientist.","bioFr":"Un scientifique.",
				"photo":{"small":"ps","medium":"pm"},"links":{"page":"https://ztfbooks.com/author/ztf?utm_source=cmfi&utm_medium=partner_api"}}`,
			"/partner/v1/series":     `{"items":[{"id":12,"slug":"the-christian-way","name":"The Christian Way","description":"To follow Jesus."}],"totalPages":1}`,
			"/partner/v1/categories": `{"items":[{"id":1,"name":"Salvation","nameFr":"Salut","topics":[]},{"id":2,"name":"Prayer and fasting","nameFr":"Prière et jeûne","topics":[{"id":31,"slug":"prayer","name":"prayer","nameFr":"prière"}]}]}`,
			"/partner/v1/daily-word": `{"date":"2026-12-30","language":"` + r.URL.Query().Get("lang") + `","text":"Aimer.","theme":null,"attribution":"Parole du jour tirée de…","book":{"id":626},
				"links":{"word":"https://ztfbooks.com/word?utm_source=cmfi","book":"b"}}`,
		}
		answer, found := answers[r.URL.Path]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(partner.Close)

	server, err := New(testStore, &utils.Config{
		Token: utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"},
		Books: utils.BooksConfig{APIKey: "ztf_test_key", URL: partner.URL},
	})
	require.NoError(t, err)
	go server.KeepBooks(t.Context())
	token, err := server.jwtAuthenticator.GenerateToken(1, "+237600000000", time.Minute)
	require.NoError(t, err)
	router := server.SetupRouter()
	// the authors, the series and the categories come just after the books
	require.Eventually(t, func() bool {
		return strings.Contains(send(t, router, http.MethodGet, token, "/v1/books/topics?language=fr", nil).Body.String(), "Prière et jeûne")
	}, 5*time.Second, 10*time.Millisecond)
	return router, token
}

func TestTheFrontOfTheBooks(t *testing.T) {
	router, token := newBooksRouter(t)

	home := send(t, router, http.MethodGet, token, "/v1/books/home?language=fr", nil)
	require.Equal(t, http.StatusOK, home.Code, home.Body.String())
	// the app sells nothing: no price ever leaves the server
	require.NotContains(t, home.Body.String(), "4.99")
	require.NotContains(t, home.Body.String(), "price")
	french := decode[booksHomeResponse](t, home)
	require.Equal(t, "fr", french.Language)
	require.Equal(t, []bookLanguage{{Code: "en", Name: "English", Count: 2}, {Code: "fr", Name: "Français", Count: 1}}, french.Languages)
	require.Equal(t, "le-chemin-de-la-vie", french.Featured.ID)
	require.Equal(t, "Le chemin de la vie", french.Featured.Title)
	require.Equal(t, "Le chemin…", french.Featured.Description)
	require.Equal(t, "Prière", french.Topics[0].Name)
	require.Empty(t, french.Series)

	// no Arabic book: English, and it says so
	english := decode[booksHomeResponse](t, send(t, router, http.MethodGet, token, "/v1/books/home?language=ar", nil))
	require.Equal(t, "en", english.Language)
	require.Equal(t, []bookGroup{{ID: "the-christian-way", Name: "The Christian Way", Count: 2, Covers: []string{"m1"}, Description: "To follow Jesus."}}, english.Series)
	// all the languages
	require.Len(t, decode[booksHomeResponse](t, send(t, router, http.MethodGet, token, "/v1/books/home", nil)).Newest, 3)
}

func TestTheBooksAreListedAndOpened(t *testing.T) {
	router, token := newBooksRouter(t)

	listed := send(t, router, http.MethodGet, token, "/v1/books?language=en&series=the-christian-way&sort=newest&page=1&size=1", nil)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var page struct {
		Content []catalogBook `json:"content"`
		Meta    MetaResponse  `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &page))
	// the first volume first; a book without a slug goes by its number
	require.Equal(t, "627", page.Content[0].ID)
	require.Equal(t, int64(2), page.Meta.Total)
	past := send(t, router, http.MethodGet, token, "/v1/books?page=9", nil)
	require.Contains(t, past.Body.String(), `"content":[]`)

	details := decode[bookDetailsResponse](t, send(t, router, http.MethodGet, token, "/v1/books/le-chemin-de-la-vie", nil))
	require.Equal(t, 212, details.Book.Pages)
	require.Equal(t, "l2", details.Book.CoverURL)
	require.Equal(t, "Tout.\n\nLentement.", details.Book.Description)
	// only the editions the app can open
	require.Equal(t, []bookEdition{{ID: "the-way-of-life", Title: "The Way of Life", Language: "en", LanguageName: "English"}}, details.Editions)

	series := decode[bookDetailsResponse](t, send(t, router, http.MethodGet, token, "/v1/books/the-way-of-life", nil))
	require.Equal(t, "627", series.SameSeries[0].ID)
	require.Contains(t, series.Book.URL, "utm_source=cmfi&utm_medium=partner_api")

	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodGet, token, "/v1/books/unknown", nil).Code)
	require.Equal(t, http.StatusBadRequest, send(t, router, http.MethodGet, token, "/v1/books?sort=price", nil).Code)
	require.Equal(t, http.StatusUnauthorized, send(t, router, http.MethodGet, "", "/v1/books/home", nil).Code)
}

func TestTheDailyWordTheAuthorsAndTheTopics(t *testing.T) {
	router, token := newBooksRouter(t)
	french := decode[booksHomeResponse](t, send(t, router, http.MethodGet, token, "/v1/books/home?language=fr", nil))
	require.Equal(t, &dailyWord{Date: "2026-12-30", Language: "fr", Text: "Aimer.", Attribution: "Parole du jour tirée de…",
		URL: "https://ztfbooks.com/word?utm_source=cmfi", BookID: "le-chemin-de-la-vie"}, french.DailyWord)
	require.Equal(t, []bookAuthor{{ID: "ztf", Name: "Zacharias Tanee Fomum", PhotoURL: "ps", Count: 1}}, french.Authors)
	// no Daily Word in Portuguese: the English one, and it says so
	require.Equal(t, "en", decode[booksHomeResponse](t, send(t, router, http.MethodGet, token, "/v1/books/home?language=pt", nil)).DailyWord.Language)

	topics := decode[[]topicCategory](t, send(t, router, http.MethodGet, token, "/v1/books/topics?language=en", nil))
	require.Equal(t, []topicCategory{{Name: "Prayer and fasting", Topics: []bookGroup{{ID: "prayer", Name: "Prayer", Count: 1, Covers: []string{}}}}}, topics)
	series := decode[[]bookGroup](t, send(t, router, http.MethodGet, token, "/v1/books/series?language=en", nil))
	require.Equal(t, "To follow Jesus.", series[0].Description)
	require.Equal(t, "[]", string(raw(t, send(t, router, http.MethodGet, token, "/v1/books/series?language=fr", nil))))

	author := decode[bookAuthor](t, send(t, router, http.MethodGet, token, "/v1/books/authors/ztf?language=fr", nil))
	require.Equal(t, bookAuthor{ID: "ztf", Name: "Zacharias Tanee Fomum", PhotoURL: "pm", Count: 1, Bio: "Un scientifique.",
		URL: "https://ztfbooks.com/author/ztf?utm_source=cmfi&utm_medium=partner_api"}, author)
	require.Equal(t, "A scientist.", decode[bookAuthor](t, send(t, router, http.MethodGet, token, "/v1/books/authors/ztf?language=en", nil)).Bio)
	require.Equal(t, http.StatusNotFound, send(t, router, http.MethodGet, token, "/v1/books/authors/unknown", nil).Code)
	require.Equal(t, http.StatusUnauthorized, send(t, router, http.MethodGet, "", "/v1/books/topics", nil).Code)
}

func raw(t *testing.T, answer *httptest.ResponseRecorder) json.RawMessage {
	t.Helper()
	var body struct {
		Content json.RawMessage `json:"content"`
	}
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &body))
	return body.Content
}

func TestWithoutAKeyThereAreNoBooks(t *testing.T) {
	server, err := New(testStore, &utils.Config{Token: utils.TokenConfig{SecretKey: strings.Repeat("k", 32), Duration: "15m"}})
	require.NoError(t, err)
	server.KeepBooks(t.Context())
	token, err := server.jwtAuthenticator.GenerateToken(1, "+237600000000", time.Minute)
	require.NoError(t, err)
	answer := send(t, server.SetupRouter(), http.MethodGet, token, "/v1/books/home", nil)
	require.Equal(t, http.StatusServiceUnavailable, answer.Code)
	require.Contains(t, answer.Body.String(), "BOOKS_UNAVAILABLE")
}

func TestTheShelfTakesTheCoversOfTheCatalogue(t *testing.T) {
	ours := readingBookRequest{Title: "La vie", TotalPages: 10, CoverURL: ztfbooks.Covers + "625-medium.jpg"}
	require.NoError(t, ours.clean())
	other := readingBookRequest{Title: "La vie", TotalPages: 10, CoverURL: "https://apiv2.ztfbooks.com.example/partner/v1/covers/1.jpg"}
	require.Error(t, other.clean())
}
