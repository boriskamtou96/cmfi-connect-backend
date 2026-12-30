package ztfbooks

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Author of published books, as its own page gives it.
type Author struct {
	Named
	// one of the two may be missing
	Bio   string `json:"bio"`
	BioFr string `json:"bioFr"`
	Photo *struct {
		Small  string `json:"small"`
		Medium string `json:"medium"`
	} `json:"photo"`
	Links *struct {
		// carries the partner code: given as it is
		Page string `json:"page"`
	} `json:"links"`
}

// Category: a group of topics.
type Category struct {
	Named
	Topics []Named `json:"topics"`
}

// about: what the catalogue says beside its books. Replaced whole.
type about struct {
	authors    []Author
	series     map[int64]string
	categories []Category
}

// readAbout reads the authors one by one (a handful), what the series are
// about, and the categories of the topics.
func (c *Catalogue) readAbout(ctx context.Context) error {
	made := about{series: map[int64]string{}}

	authors, err := pages[Author](ctx, c, "/authors")
	if err != nil {
		return err
	}
	for _, author := range authors {
		// the list has no biography
		err := c.patient(ctx, "/authors/"+strconv.FormatInt(author.ID, 10), nil, &author)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		made.authors = append(made.authors, author)
	}

	series, err := pages[struct {
		Named
		Description string `json:"description"`
	}](ctx, c, "/series")
	if err != nil {
		return err
	}
	for _, one := range series {
		// often its name again, or a part of it
		if words := strings.TrimSpace(one.Description); !strings.Contains(fold(one.Name), fold(words)) {
			made.series[one.ID] = words
		}
	}

	var categories struct {
		Items []Category `json:"items"`
	}
	if err := c.patient(ctx, "/categories", nil, &categories); err != nil {
		return err
	}
	made.categories = categories.Items
	c.about.Store(&made)
	return nil
}

// pages reads a list to its end.
func pages[T any](ctx context.Context, c *Catalogue, path string) ([]T, error) {
	var all []T
	params := url.Values{"size": {strconv.Itoa(pageSize)}}
	for page := 1; ; page++ {
		var answer struct {
			Items      []T `json:"items"`
			TotalPages int `json:"totalPages"`
		}
		params.Set("page", strconv.Itoa(page))
		if err := c.patient(ctx, path, params, &answer); err != nil {
			return nil, err
		}
		all = append(all, answer.Items...)
		if len(answer.Items) == 0 || page >= answer.TotalPages {
			return all, nil
		}
	}
}

// Author by its key.
func (c *Catalogue) Author(key string) (Author, bool) {
	if known := c.about.Load(); known != nil {
		for _, author := range known.authors {
			if author.Key() == key {
				return author, true
			}
		}
	}
	return Author{}, false
}

// SeriesAbout: a few words on a series, "" without any.
func (c *Catalogue) SeriesAbout(id int64) string {
	if known := c.about.Load(); known != nil {
		return known.series[id]
	}
	return ""
}

// Categories of the topics, in the order of ZTF Books.
func (c *Catalogue) Categories() []Category {
	if known := c.about.Load(); known != nil {
		return known.categories
	}
	return nil
}

// Word is the Daily Word. Their terms: the text and its attribution shown as
// they are, together, in their own language, with a link to its page.
type Word struct {
	Date        string `json:"date"`
	Language    string `json:"language"`
	Text        string `json:"text"`
	Theme       string `json:"theme"`
	Attribution string `json:"attribution"`
	Book        *struct {
		ID int64 `json:"id"`
	} `json:"book"`
	Links *struct {
		Word string `json:"word"`
		Book string `json:"book"`
	} `json:"links"`
}

// WordLanguages: the Daily Word exists in these two.
var WordLanguages = []string{"en", "fr"}

// their day starts in West Africa, an hour before UTC
var wordZone = time.FixedZone("WAT", 60*60)

// DailyWord of today, read once a day for all the members; the one before
// while they don't answer.
func (c *Catalogue) DailyWord(ctx context.Context, language string) (Word, bool) {
	if !slices.Contains(WordLanguages, language) {
		return Word{}, false
	}
	c.wordsMu.Lock()
	defer c.wordsMu.Unlock()
	now := time.Now()
	today := now.In(wordZone).Format(time.DateOnly)
	kept := c.words[language]
	if kept.word.Date != today && now.After(kept.again) {
		ctx, cancel := context.WithTimeout(ctx, wordWait)
		defer cancel()
		var read Word
		err := c.client.get(ctx, "/daily-word", url.Values{"lang": {language}}, &read)
		switch {
		case err == nil && read.Text != "" && read.Attribution != "" && read.Language == language:
			// that of an earlier day: today's may still come
			kept.word, kept.again = read, now.Add(changesEvery)
		case err == nil || errors.Is(err, errNotFound):
			kept.word, kept.again = Word{}, now.Add(changesEvery)
		default:
			slog.Info("ZTF Books daily word not read", "language", language, "error", err)
			kept.again = now.Add(pageAgain)
		}
		c.words[language] = kept
	}
	return kept.word, kept.word.Text != ""
}

// keptWord: when a word that isn't today's may be asked again.
type keptWord struct {
	word  Word
	again time.Time
}

// Page of the word, else of its book: one of them must go with it.
func (w Word) Page() string {
	if w.Links == nil {
		return ""
	}
	return cmp.Or(w.Links.Word, w.Links.Book)
}
