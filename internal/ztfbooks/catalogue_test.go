package ztfbooks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// partner answers like the Partner API.
type partner struct {
	mu     sync.Mutex
	books  []map[string]any
	calls  []string
	word   map[string]any
	refuse func(path string) (status int, retryAfter string)
}

func book(id int, slug, title, language string, more map[string]any) map[string]any {
	made := map[string]any{
		"id": id, "slug": slug, "title": title, "language": language, "subtitle": nil,
		"authors": []map[string]any{{"id": 1, "slug": "z-t-fomum", "name": "Zacharias Tanee Fomum"}},
		"cover":   map[string]any{"small": "s", "medium": fmt.Sprintf("m%d", id), "large": fmt.Sprintf("l%d", id)},
		"ebook":   map[string]any{"free": false, "price": "4.99", "currency": "EUR"},
		"links":   map[string]any{"page": "https://ztfbooks.com/books/" + slug + "?utm_source=cmfi&utm_medium=partner_api"},
		"series":  []any{}, "topics": []any{}, "publishedAt": fmt.Sprintf("2026-03-%02dT09:30:00Z", id),
		"updatedAt": "2026-12-20T16:05:12Z", "a_field_added_later": true,
	}
	for key, value := range more {
		made[key] = value
	}
	return made
}

func (p *partner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := r.URL.Path[len("/partner/v1"):]
	p.calls = append(p.calls, path)
	if r.Header.Get("X-API-Key") != "ztf_test_key" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if p.refuse != nil {
		if status, retryAfter := p.refuse(path); status != 0 {
			w.Header().Set("Retry-After", retryAfter)
			w.WriteHeader(status)
			return
		}
	}
	answer := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	switch path {
	case "/books":
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		// two by two, whatever the size asked: the pages are followed
		found := p.books
		if r.URL.Query().Has("updatedSince") {
			found = slices.DeleteFunc(slices.Clone(found), func(one map[string]any) bool { return one["changed"] == nil })
		}
		from, to := min((page-1)*2, len(found)), min(page*2, len(found))
		answer(map[string]any{"items": found[from:to], "page": page, "totalPages": (len(found) + 1) / 2})
	case "/book-ids":
		ids := []any{}
		for _, one := range p.books {
			ids = append(ids, one["id"])
		}
		answer(map[string]any{"ids": ids, "total": len(ids)})
	case "/languages":
		answer(map[string]any{"items": []map[string]any{{"tag": "fr", "name": "French", "endonym": "Français"}, {"tag": "en", "name": "English", "endonym": nil}}})
	case "/authors":
		answer(map[string]any{"items": []map[string]any{{"id": 1, "slug": "z-t-fomum", "name": "Zacharias Tanee Fomum"}}, "totalPages": 1})
	case "/authors/1":
		answer(map[string]any{"id": 1, "slug": "z-t-fomum", "name": "Zacharias Tanee Fomum", "bio": "A scientist.", "bioFr": "Un scientifique.",
			"photo": map[string]any{"small": "ps", "medium": "pm"}, "links": map[string]any{"page": "https://ztfbooks.com/author/z-t-fomum?utm_source=cmfi"}})
	case "/series":
		// one a page
		all := []map[string]any{{"id": 12, "slug": "la-voie", "name": "La voie chrétienne", "description": " Suivre Jésus. "}, {"id": 13, "slug": "chants", "name": "Chants et cantiques", "description": "Cantiques "}}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		answer(map[string]any{"items": all[page-1 : page], "totalPages": 2})
	case "/categories":
		answer(map[string]any{"items": []map[string]any{{"id": 2, "name": "Prayer and fasting", "nameFr": "Prière et jeûne", "topics": []map[string]any{{"id": 31, "slug": "prayer", "name": "Prayer", "nameFr": "Prière"}}}}})
	case "/daily-word":
		if p.word == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p.word["language"] = r.URL.Query().Get("lang")
		answer(p.word)
	default:
		for _, one := range p.books {
			if path == fmt.Sprintf("/books/%d", one["id"]) {
				whole := book(one["id"].(int), one["slug"].(string), one["title"].(string), one["language"].(string), one)
				whole["description"] = "All of it."
				whole["pageCount"] = 212
				answer(whole)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *partner) count(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, call := range p.calls {
		if call == path {
			count++
		}
	}
	return count
}

// open gives a catalogue whose calls go straight to [p], without a network
// (the time of synctest passes at once).
func open(t *testing.T, p *partner) *Catalogue {
	t.Helper()
	made := New("https://partner.test", "ztf_test_key")
	made.client.http.Transport = direct{p}
	return made
}

type direct struct{ handler http.Handler }

func (d direct) RoundTrip(r *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	d.handler.ServeHTTP(recorder, r)
	return recorder.Result(), nil
}

func titles(books []Book) []string {
	names := []string{}
	for _, one := range books {
		names = append(names, one.Title)
	}
	return names
}

func shelf() *partner {
	series := func(volume int) []map[string]any {
		return []map[string]any{{"id": 12, "slug": "la-voie", "name": "La voie chrétienne", "volume": volume}}
	}
	prayer := []map[string]any{{"id": 31, "slug": "prayer", "name": "Prayer", "nameFr": "Prière"}}
	return &partner{books: []map[string]any{
		book(1, "obeissance", "Le chemin de l'obéissance", "fr", map[string]any{"series": series(2)}),
		book(2, "vie", "Le chemin de la vie", "fr", map[string]any{"series": series(1), "ebook": map[string]any{"free": true}}),
		book(3, "jeune", "Le jeûne", "fr", map[string]any{"topics": prayer}),
		book(4, "the-way", "The Way of Life", "en", nil),
		book(5, "oracao", "A oração", "pt-BR", map[string]any{"topics": prayer}),
		book(6, "papier", "Seulement imprimé", "fr", map[string]any{"ebook": nil}),
	}}
}

func TestTheCatalogueIsReadPageByPageThenSearched(t *testing.T) {
	p := shelf()
	c := open(t, p)
	require.NoError(t, c.sync(context.Background()))
	require.Equal(t, 3, p.count("/books"))
	require.True(t, c.Ready(context.Background()))

	// the newest first; a book only on paper stays out
	require.Equal(t, []string{"Le jeûne", "Le chemin de la vie", "Le chemin de l'obéissance"}, titles(c.Find(Filter{Language: "fr"})))
	require.Equal(t, []string{"Le chemin de la vie"}, titles(c.Find(Filter{Free: true})))
	// a series in its order
	require.Equal(t, []string{"Le chemin de la vie", "Le chemin de l'obéissance"}, titles(c.Find(Filter{Series: "la-voie"})))
	// a topic is found by its French name, without its accent
	require.Equal(t, []string{"A oração", "Le jeûne"}, titles(c.Find(Filter{Search: "PRIERE"})))
	require.Equal(t, []string{"A oração"}, titles(c.Find(Filter{Topic: "prayer", Language: "pt"})))
	require.Len(t, c.Find(Filter{Author: "Zacharias Tanee Fomum"}), 5)
	require.Empty(t, c.Find(Filter{Search: "chemin rien"}))
	require.Equal(t, "Français", c.LanguageName("fr"))
	require.Equal(t, "English", c.LanguageName("en"))
	require.Equal(t, Language{Tag: "fr", Name: "Français", Count: 3}, c.Languages()[0])
}

func TestOnlyWhatChangedIsReadAgain(t *testing.T) {
	p := shelf()
	c := open(t, p)
	require.NoError(t, c.sync(context.Background()))

	p.books[2]["title"], p.books[2]["changed"] = "Le jeûne et la prière", true
	p.calls = nil
	require.NoError(t, c.sync(context.Background()))
	require.Equal(t, []string{"/books"}, p.calls)
	require.Equal(t, "Le jeûne et la prière", c.Find(Filter{Language: "fr"})[0].Title)
	require.Len(t, c.Find(Filter{}), 5)

	// once a day: the books withdrawn leave
	p.books = p.books[1:]
	c.checkedAt = time.Now().Add(-checkEvery)
	require.NoError(t, c.sync(context.Background()))
	require.Len(t, c.Find(Filter{}), 4)
	_, found := c.Book(context.Background(), "obeissance")
	require.False(t, found)
}

func TestABookIsReadOnceAndSurvivesARefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := shelf()
		c := open(t, p)
		require.NoError(t, c.sync(t.Context()))

		// refused: what the copy knows, and no other call before the time given
		p.refuse = func(string) (int, string) { return http.StatusTooManyRequests, "30" }
		read, found := c.Book(t.Context(), "vie")
		require.True(t, found)
		require.Zero(t, read.PageCount)
		_, _ = c.Book(t.Context(), "jeune")
		require.Equal(t, 1, p.count("/books/2")+p.count("/books/3"))

		// a minute later, one call for all who open it together
		p.refuse = nil
		time.Sleep(pageAgain)
		var opened sync.WaitGroup
		for range 20 {
			opened.Go(func() {
				read, _ := c.Book(t.Context(), "jeune")
				if read.PageCount != 212 || read.Description != "All of it." {
					t.Errorf("read %+v", read)
				}
			})
		}
		opened.Wait()
		require.Equal(t, 1, p.count("/books/3"))

		// out of the catalogue: nobody is asked
		_, found = c.Book(t.Context(), "unknown")
		require.False(t, found)
		require.Zero(t, p.count("/books/unknown"))
	})
}

// silent never answers: only the end of the call frees it.
type silent struct{}

func (silent) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestNobodyWaitsLongForASlowPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := open(t, shelf())
		require.NoError(t, c.sync(t.Context()))
		c.client.http.Transport = silent{}
		started := time.Now()
		// one after the other, as members in line for the same book
		for range 20 {
			read, found := c.Book(t.Context(), "jeune")
			require.True(t, found)
			require.Equal(t, "Le jeûne", read.Title)
		}
		require.Equal(t, pageWait, time.Since(started))
	})
}

func TestAFullMinuteIsWaitedAndAFailureKeepsTheCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := shelf()
		c := open(t, p)
		refused := false
		p.refuse = func(path string) (int, string) {
			if path == "/book-ids" && !refused {
				refused = true
				return http.StatusTooManyRequests, "30"
			}
			return 0, ""
		}
		ctx, stop := context.WithCancel(t.Context())
		started := time.Now()
		go c.Run(ctx)
		require.True(t, c.Ready(ctx))
		require.Equal(t, 30*time.Second, time.Since(started))
		require.Equal(t, 3, p.count("/books"))

		// their server is down for a while: the books stay
		p.mu.Lock()
		p.refuse = func(string) (int, string) { return http.StatusInternalServerError, "" }
		p.mu.Unlock()
		time.Sleep(6 * time.Hour)
		require.Len(t, c.Find(Filter{}), 5)
		// asked less and less often
		require.Less(t, p.count("/books"), 20)
		stop()
		synctest.Wait()
	})
}

func TestTheKeyDoesNotFollowARedirect(t *testing.T) {
	c := open(t, nil)
	followed := false
	c.client.http.Transport = direct{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "partner.test" {
			followed = true
		}
		http.Redirect(w, r, "https://elsewhere.test/", http.StatusFound)
	})}
	require.Error(t, c.sync(context.Background()))
	require.False(t, followed)
}

func TestTheAuthorsTheSeriesAndTheCategories(t *testing.T) {
	p := shelf()
	c := open(t, p)
	// they fail: the books are there all the same
	p.refuse = func(path string) (int, string) {
		if path == "/series" {
			return http.StatusInternalServerError, ""
		}
		return 0, ""
	}
	require.NoError(t, c.sync(context.Background()))
	require.True(t, c.Ready(context.Background()))
	require.Len(t, c.Find(Filter{}), 5)
	require.Empty(t, c.Categories())

	// then read again with what changed, and no more that day
	p.refuse = nil
	require.NoError(t, c.sync(context.Background()))
	author, found := c.Author("z-t-fomum")
	require.True(t, found)
	require.Equal(t, "Un scientifique.", author.BioFr)
	require.Equal(t, "pm", author.Photo.Medium)
	require.Equal(t, "Suivre Jésus.", c.SeriesAbout(12))
	// its name again says nothing
	require.Empty(t, c.SeriesAbout(13))
	require.Equal(t, "Prière et jeûne", c.Categories()[0].NameFr)
	require.Equal(t, "prayer", c.Categories()[0].Topics[0].Key())
	p.calls = nil
	require.NoError(t, c.sync(context.Background()))
	require.Equal(t, []string{"/books"}, p.calls)
	// by its key too
	require.Len(t, c.Find(Filter{Author: "z-t-fomum"}), 5)
}

func TestTheDailyWordIsReadOnceADay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := shelf()
		c := open(t, p)
		say := func(text string) {
			p.word = map[string]any{"date": time.Now().In(wordZone).Format(time.DateOnly), "text": text, "attribution": "Daily Word from…",
				"book": map[string]any{"id": 2}, "links": map[string]any{"word": "w", "book": "b"}}
		}
		// none at all: asked again an hour later
		for range 3 {
			_, found := c.DailyWord(t.Context(), "fr")
			require.False(t, found)
		}
		require.Equal(t, 1, p.count("/daily-word"))
		time.Sleep(changesEvery + time.Second)

		say("Aimer.")
		var read sync.WaitGroup
		for range 20 {
			read.Go(func() {
				if word, _ := c.DailyWord(t.Context(), "fr"); word.Text != "Aimer." || word.Page() != "w" {
					t.Errorf("read %+v", word)
				}
			})
		}
		read.Wait()
		require.Equal(t, 2, p.count("/daily-word"))
		english, _ := c.DailyWord(t.Context(), "en")
		require.Equal(t, "en", english.Language)
		// nothing asked for a language they don't have
		_, found := c.DailyWord(t.Context(), "pt")
		require.False(t, found)
		require.Equal(t, 3, p.count("/daily-word"))

		// the next day, their server is down: the one before stays
		time.Sleep(24 * time.Hour)
		p.refuse = func(string) (int, string) { return http.StatusInternalServerError, "" }
		word, found := c.DailyWord(t.Context(), "fr")
		require.True(t, found)
		require.Equal(t, "Aimer.", word.Text)
		// back: today's
		p.refuse = nil
		say("Prier.")
		time.Sleep(pageAgain + time.Second)
		word, _ = c.DailyWord(t.Context(), "fr")
		require.Equal(t, "Prier.", word.Text)
	})
}

func TestANameStartsWithACapital(t *testing.T) {
	require.Equal(t, "Évangile", Capitalized("évangile"))
	require.Empty(t, Capitalized(""))
}
