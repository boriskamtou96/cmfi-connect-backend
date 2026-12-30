package ztfbooks

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	pageSize = 100
	// what changed is asked every hour
	changesEvery = time.Hour
	// the books withdrawn, and the languages, once a day
	checkEvery = 24 * time.Hour
	// a new name of an author, a series or a topic doesn't mark its books as
	// changed: everything is read again from time to time
	wholeEvery = 7 * 24 * time.Hour
	// a page refused for the minute is asked again; for the day, it isn't
	longestWait = 2 * time.Minute
	// books of /book-ids missing from the copy, read one by one
	mostMissing = 10
	// a member who opens a book waits for its page no longer than this, then
	// sees what the copy knows; it is asked again a minute later
	pageWait  = 5 * time.Second
	pageAgain = time.Minute
	// the front of the bookshop waits for the Daily Word no longer than this
	wordWait = 3 * time.Second
)

// Book of the catalogue, with their names. A field they add is ignored.
type Book struct {
	ID       int64   `json:"id"`
	Slug     string  `json:"slug"`
	Title    string  `json:"title"`
	Subtitle string  `json:"subtitle"`
	Language string  `json:"language"`
	Authors  []Named `json:"authors"`
	Cover    *struct {
		Small  string `json:"small"`
		Medium string `json:"medium"`
		Large  string `json:"large"`
	} `json:"cover"`
	// nil: only printed
	Ebook *struct {
		Free bool `json:"free"`
	} `json:"ebook"`
	Links *struct {
		// carries the partner code: given as it is
		Page string `json:"page"`
	} `json:"links"`
	PublishedAt      string   `json:"publishedAt"`
	Series           []Volume `json:"series"`
	Topics           []Named  `json:"topics"`
	ShortDescription string   `json:"shortDescription"`

	// only on its own page (GET /books/{id})
	Description string    `json:"description"`
	PageCount   int       `json:"pageCount"`
	Editions    []Edition `json:"editions"`
	UpdatedAt   string    `json:"updatedAt"`

	// what the search reads, without accents nor capitals
	title, words string
}

// Named: an author or a topic.
type Named struct {
	ID     int64  `json:"id"`
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	NameFr string `json:"nameFr"`
}

// Volume: a series the book belongs to.
type Volume struct {
	ID     int64  `json:"id"`
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Volume int    `json:"volume"`
}

// Edition: the same book in another language.
type Edition struct {
	ID       int64  `json:"id"`
	Language string `json:"language"`
	Title    string `json:"title"`
}

// Key names a thing in our addresses: its slug, its number without one.
func Key(id int64, slug string) string {
	if slug != "" {
		return slug
	}
	return strconv.FormatInt(id, 10)
}

func (b Book) Key() string   { return Key(b.ID, b.Slug) }
func (n Named) Key() string  { return Key(n.ID, n.Slug) }
func (v Volume) Key() string { return Key(v.ID, v.Slug) }

// VolumeIn is the place of the book in a series (false when not in it).
func (b Book) VolumeIn(series string) (int, bool) {
	for _, one := range b.Series {
		if one.Key() == series {
			return one.Volume, true
		}
	}
	return 0, false
}

// Filter: every part given must match. [Language] "pt" also takes "pt-BR";
// [Author] is a key or a name.
type Filter struct {
	Search, Language, Series, Topic, Author string
	Free                                    bool
	ByTitle                                 bool
}

// copied is the catalogue at a moment: never changed, replaced whole.
type copied struct {
	// the newest first
	books     []Book
	byKey     map[string]int
	byID      map[int64]int
	languages map[string]string
}

// Catalogue is our copy of theirs: empty until [Run] has read it.
type Catalogue struct {
	client *client
	now    atomic.Pointer[copied]
	ready  chan struct{}
	first  sync.Once

	about atomic.Pointer[about]
	// of the last readings that went well; only [Run] touches them
	changesAt, checkedAt, wholeAt, aboutAt time.Time

	mu      sync.Mutex
	details map[int64]*detail

	wordsMu sync.Mutex
	words   map[string]keptWord
}

// detail: a book as its own page gives it, read once until the book changes.
type detail struct {
	mu   sync.Mutex
	book *Book
	// of the last failure
	failedAt time.Time
}

func New(address, key string) *Catalogue {
	return &Catalogue{
		client:  newClient(address, key),
		ready:   make(chan struct{}),
		details: map[int64]*detail{},
		words:   map[string]keptWord{},
	}
}

// Run keeps the copy up to date until [ctx] ends. After a failure the copy
// stays as it was, and the pause grows from a minute to an hour.
func (c *Catalogue) Run(ctx context.Context) {
	pause := time.Minute
	for {
		wait := changesEvery
		if err := c.sync(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			wait = pause
			pause = min(pause*2, changesEvery)
			var limited limitedError
			if errors.As(err, &limited) {
				wait = max(wait, limited.wait)
			}
			slog.Warn("ZTF Books catalogue not read", "error", err, "again_in", wait.String())
		} else {
			pause = time.Minute
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

// Ready waits for the first reading, or for the end of [ctx].
func (c *Catalogue) Ready(ctx context.Context) bool {
	select {
	case <-c.ready:
		return true
	default:
	}
	select {
	case <-c.ready:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *Catalogue) sync(ctx context.Context) error {
	// noted before the first call: a change during the reading comes back in
	// the next one
	started := time.Now()
	old := c.now.Load()
	whole := old == nil || started.Sub(c.wholeAt) >= wholeEvery

	books := map[int64]Book{}
	languages := map[string]string{}
	params := url.Values{"sort": {"updated"}, "size": {strconv.Itoa(pageSize)}}
	if !whole {
		for _, book := range old.books {
			books[book.ID] = book
		}
		languages = old.languages
		params.Set("updatedSince", c.changesAt.UTC().Format(time.RFC3339))
	}
	changed := 0
	for page := 1; ; page++ {
		var answer struct {
			Items      []Book `json:"items"`
			TotalPages int    `json:"totalPages"`
		}
		params.Set("page", strconv.Itoa(page))
		if err := c.patient(ctx, "/books", params, &answer); err != nil {
			return err
		}
		for _, book := range answer.Items {
			books[book.ID] = book
			changed++
		}
		if len(answer.Items) == 0 || page >= answer.TotalPages {
			break
		}
	}

	check := whole || started.Sub(c.checkedAt) >= checkEvery
	if check {
		var err error
		if languages, err = c.check(ctx, books); err != nil {
			return err
		}
	}
	if changed > 0 || check {
		c.now.Store(newCopy(books, languages))
	}
	c.first.Do(func() { close(c.ready) })

	c.changesAt = started
	if check {
		c.checkedAt = started
	}
	if whole {
		c.wholeAt = started
		slog.Info("ZTF Books catalogue read", "books", len(books))
	}
	// after the books: they never wait for it, nor go without it
	if started.Sub(c.aboutAt) >= checkEvery {
		if err := c.readAbout(ctx); err != nil {
			slog.Warn("ZTF Books authors, series and categories not read", "error", err)
		} else {
			c.aboutAt = started
		}
	}
	return nil
}

// check takes out the books withdrawn, adds the few a page may have skipped
// (the pages move when a book changes during the reading), and reads the
// names of the languages.
func (c *Catalogue) check(ctx context.Context, books map[int64]Book) (map[string]string, error) {
	var published struct {
		IDs []int64 `json:"ids"`
	}
	if err := c.patient(ctx, "/book-ids", nil, &published); err != nil {
		return nil, err
	}
	if len(published.IDs) > 0 {
		kept := make(map[int64]bool, len(published.IDs))
		missing := 0
		for _, id := range published.IDs {
			kept[id] = true
			if _, known := books[id]; known || missing >= mostMissing {
				continue
			}
			missing++
			var book Book
			err := c.patient(ctx, "/books/"+strconv.FormatInt(id, 10), nil, &book)
			if errors.Is(err, errNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			books[id] = book
		}
		maps.DeleteFunc(books, func(id int64, _ Book) bool { return !kept[id] })
	}

	var answer struct {
		Items []struct {
			Tag     string `json:"tag"`
			Name    string `json:"name"`
			Endonym string `json:"endonym"`
		} `json:"items"`
	}
	if err := c.patient(ctx, "/languages", nil, &answer); err != nil {
		return nil, err
	}
	languages := make(map[string]string, len(answer.Items))
	for _, one := range answer.Items {
		languages[one.Tag] = Capitalized(cmp.Or(one.Endonym, one.Name, one.Tag))
	}
	return languages, nil
}

// patient waits when the minute is full, three times at most.
func (c *Catalogue) patient(ctx context.Context, path string, params url.Values, into any) error {
	for tries := 1; ; tries++ {
		err := c.client.get(ctx, path, params, into)
		var limited limitedError
		if !errors.As(err, &limited) || limited.wait > longestWait || tries == 3 {
			return err
		}
		if !sleep(ctx, limited.wait) {
			return ctx.Err()
		}
	}
}

func sleep(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func newCopy(books map[int64]Book, languages map[string]string) *copied {
	made := &copied{books: make([]Book, 0, len(books)), byKey: make(map[string]int, len(books)), byID: make(map[int64]int, len(books)), languages: languages}
	for _, book := range books {
		// the app is for reading: a book that only exists on paper stays out
		book.Title = strings.TrimSpace(book.Title)
		if book.Ebook == nil || book.Title == "" {
			continue
		}
		book.title = fold(book.Title)
		words := []string{book.Title, book.Subtitle}
		for _, author := range book.Authors {
			words = append(words, author.Name)
		}
		for _, series := range book.Series {
			words = append(words, series.Name)
		}
		for _, topic := range book.Topics {
			words = append(words, topic.Name, topic.NameFr)
		}
		book.words = fold(strings.Join(words, " "))
		made.books = append(made.books, book)
	}
	slices.SortFunc(made.books, func(a, b Book) int {
		return cmp.Or(cmp.Compare(b.PublishedAt, a.PublishedAt), cmp.Compare(b.ID, a.ID))
	})
	for i, book := range made.books {
		made.byKey[book.Key()] = i
		made.byID[book.ID] = i
	}
	return made
}

// Capitalized: "français" stands alone in the app, as "Français".
func Capitalized(name string) string {
	if name == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(name)
	return string(unicode.ToTitle(first)) + name[size:]
}

// fold: "Prière" and "PRIERE" are the same word.
func fold(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(text))
}

// speaks: "pt" also takes "pt-BR"; "" takes everything.
func speaks(book Book, language string) bool {
	return language == "" || strings.EqualFold(book.Language, language) ||
		(len(book.Language) > len(language) && book.Language[len(language)] == '-' &&
			strings.EqualFold(book.Language[:len(language)], language))
}

// Find gives the books that match, the newest first; the books of a series
// in its order; those whose title has the words searched before the others.
func (c *Catalogue) Find(filter Filter) []Book {
	current := c.now.Load()
	if current == nil {
		return nil
	}
	searched := strings.Fields(fold(filter.Search))
	has := func(text string) bool {
		return !slices.ContainsFunc(searched, func(word string) bool { return !strings.Contains(text, word) })
	}
	var found []Book
	for _, book := range current.books {
		_, inSeries := book.VolumeIn(filter.Series)
		switch {
		case !speaks(book, filter.Language),
			filter.Free && !book.Ebook.Free,
			filter.Series != "" && !inSeries,
			filter.Topic != "" && !slices.ContainsFunc(book.Topics, func(topic Named) bool { return topic.Key() == filter.Topic }),
			filter.Author != "" && !slices.ContainsFunc(book.Authors, func(author Named) bool { return author.Key() == filter.Author || author.Name == filter.Author }),
			!has(book.words):
			continue
		}
		found = append(found, book)
	}
	switch {
	case filter.Series != "":
		slices.SortStableFunc(found, func(a, b Book) int {
			first, _ := a.VolumeIn(filter.Series)
			second, _ := b.VolumeIn(filter.Series)
			return cmp.Or(cmp.Compare(first, second), cmp.Compare(a.title, b.title))
		})
	case filter.ByTitle:
		slices.SortStableFunc(found, func(a, b Book) int { return cmp.Compare(a.title, b.title) })
	case len(searched) > 0:
		slices.SortStableFunc(found, func(a, b Book) int {
			first, second := has(a.title), has(b.title)
			if first == second {
				return 0
			}
			if first {
				return -1
			}
			return 1
		})
	}
	return found
}

// Language spoken by a tag: how it names itself, and its books.
type Language struct {
	Tag, Name string
	Count     int
}

// Languages with books in them, the most books first.
func (c *Catalogue) Languages() []Language {
	current := c.now.Load()
	if current == nil {
		return nil
	}
	tags := map[string]bool{}
	for _, book := range current.books {
		if book.Language != "" {
			tags[book.Language] = true
		}
	}
	languages := make([]Language, 0, len(tags))
	for tag := range tags {
		one := Language{Tag: tag, Name: c.LanguageName(tag)}
		for _, book := range current.books {
			if speaks(book, tag) {
				one.Count++
			}
		}
		languages = append(languages, one)
	}
	slices.SortFunc(languages, func(a, b Language) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Tag, b.Tag))
	})
	return languages
}

// LanguageName is how the language names itself.
func (c *Catalogue) LanguageName(tag string) string {
	if current := c.now.Load(); current != nil {
		return cmp.Or(current.languages[tag], tag)
	}
	return tag
}

// Known is a book of the copy by its number.
func (c *Catalogue) Known(id int64) (Book, bool) {
	if current := c.now.Load(); current != nil {
		if place, found := current.byID[id]; found {
			return current.books[place], true
		}
	}
	return Book{}, false
}

// Book by its key, as its own page gives it: the whole description, the
// pages, the other languages. Read from ZTF Books once, then again when the
// book changes; when they don't answer, what the copy knows. A key out of the
// catalogue asks them nothing (the calls are counted).
func (c *Catalogue) Book(ctx context.Context, key string) (Book, bool) {
	current := c.now.Load()
	if current == nil {
		return Book{}, false
	}
	place, found := current.byKey[key]
	if !found {
		return Book{}, false
	}
	book := current.books[place]

	c.mu.Lock()
	kept := c.details[book.ID]
	if kept == nil {
		kept = &detail{}
		c.details[book.ID] = kept
	}
	c.mu.Unlock()

	// one call for the members who open the same book together
	kept.mu.Lock()
	defer kept.mu.Unlock()
	stale := kept.book == nil || kept.book.UpdatedAt != book.UpdatedAt
	if stale && time.Since(kept.failedAt) >= pageAgain {
		ctx, cancel := context.WithTimeout(ctx, pageWait)
		defer cancel()
		var read Book
		if err := c.client.get(ctx, "/books/"+strconv.FormatInt(book.ID, 10), nil, &read); err != nil {
			slog.Info("ZTF Books page not read", "book", book.ID, "error", err)
			kept.failedAt = time.Now()
		} else {
			// the copy says when it changed: a newer page waits for the copy
			read.UpdatedAt = book.UpdatedAt
			read.Title = strings.TrimSpace(read.Title)
			kept.book = &read
		}
	}
	if kept.book == nil {
		return book, true
	}
	return *kept.book, true
}
