package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/ztfbooks"
	"github.com/gin-gonic/gin"
)

// Livres: the catalogue of ZTF Books, from the copy this server keeps. The
// prices are never sent: the app shows none and sells nothing (App Store
// 3.1.1, Google Play Payments).

const (
	booksInRow    = 12
	seriesInRow   = 12
	topicsShown   = 16
	seriesCovers  = 3
	booksPageSize = 24
	// the first reading of the catalogue after a start takes some seconds
	booksWait = 8 * time.Second
)

type catalogBook struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Author       string `json:"author"`
	Language     string `json:"language"`
	LanguageName string `json:"language_name"`
	CoverURL     string `json:"cover_url"`
	Series       string `json:"series"`
	SeriesID     string `json:"series_id"`
	Pages        int    `json:"pages"`
	Free         bool   `json:"free"`
	// with our partner code: opened and shared as it is
	URL         string      `json:"url"`
	Description string      `json:"description"`
	Topics      []bookGroup `json:"topics"`
}

type bookGroup struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Count  int      `json:"count"`
	Covers []string `json:"covers"`
}

type bookLanguage struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type booksHomeResponse struct {
	// the language of these books: the one asked, or English when the
	// catalogue has none in it; "" for all
	Language  string         `json:"language"`
	Languages []bookLanguage `json:"languages"`
	Featured  *catalogBook   `json:"featured"`
	Free      []catalogBook  `json:"free"`
	Newest    []catalogBook  `json:"newest"`
	Series    []bookGroup    `json:"series"`
	Topics    []bookGroup    `json:"topics"`
}

type bookEdition struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Language     string `json:"language"`
	LanguageName string `json:"language_name"`
}

type bookDetailsResponse struct {
	Book       catalogBook   `json:"book"`
	SameSeries []catalogBook `json:"same_series"`
	Editions   []bookEdition `json:"editions"`
}

// KeepBooks keeps the copy of the catalogue up to date until [ctx] ends;
// nothing without ZTF_BOOKS_API_KEY.
func (s *Server) KeepBooks(ctx context.Context) {
	if s.books != nil {
		s.books.Run(ctx)
	}
}

// catalogue is the copy once read, else 503 BOOKS_UNAVAILABLE.
func (s *Server) catalogue(c *gin.Context) (*ztfbooks.Catalogue, bool) {
	if s.books != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), booksWait)
		defer cancel()
		if s.books.Ready(ctx) {
			return s.books, true
		}
	}
	c.JSON(http.StatusServiceUnavailable, NewErrorResponse(http.StatusServiceUnavailable,
		"BOOKS_UNAVAILABLE", errors.New("the books can't be read on this server for now")))
	return nil, false
}

// toCatalogBook for a list: the medium cover, no description.
func toCatalogBook(books *ztfbooks.Catalogue, book ztfbooks.Book) catalogBook {
	made := catalogBook{
		ID:       book.Key(),
		Title:    book.Title,
		Language: book.Language,
		CoverURL: coverOf(book),
		Pages:    book.PageCount,
		Free:     book.Ebook != nil && book.Ebook.Free,
		Topics:   []bookGroup{},
	}
	if book.Language != "" {
		made.LanguageName = books.LanguageName(book.Language)
	}
	if len(book.Authors) > 0 {
		made.Author = book.Authors[0].Name
	}
	if len(book.Series) > 0 {
		made.Series, made.SeriesID = book.Series[0].Name, book.Series[0].Key()
	}
	if book.Links != nil {
		made.URL = book.Links.Page
	}
	return made
}

func coverOf(book ztfbooks.Book) string {
	if book.Cover == nil {
		return ""
	}
	return book.Cover.Medium
}

func toCatalogBooks(books *ztfbooks.Catalogue, found []ztfbooks.Book) []catalogBook {
	made := make([]catalogBook, 0, len(found))
	for _, book := range found {
		made = append(made, toCatalogBook(books, book))
	}
	return made
}

// topicName in the language of the books shown: French, else English.
func topicName(topic ztfbooks.Named, language string) string {
	if language == "fr" || strings.HasPrefix(language, "fr-") {
		return cmp.Or(topic.NameFr, topic.Name)
	}
	return cmp.Or(topic.Name, topic.NameFr)
}

// booksLanguage: the tag of the catalogue to show for the one asked ("pt-BR",
// else a Portuguese), else English, else all.
func booksLanguage(languages []ztfbooks.Language, asked string) string {
	if asked == "" {
		return ""
	}
	base, _, _ := strings.Cut(asked, "-")
	for _, wanted := range []string{asked, base, "en"} {
		best := ""
		for _, one := range languages {
			if strings.EqualFold(one.Tag, wanted) {
				return one.Tag
			}
			tagBase, _, _ := strings.Cut(one.Tag, "-")
			// the languages come the most books first
			if best == "" && strings.EqualFold(tagBase, wanted) {
				best = one.Tag
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

type booksHomeQuery struct {
	Language string `form:"language" binding:"max=35"`
}

// GET /v1/books/home?language=: the front of the bookshop.
func (s *Server) getBooksHome(c *gin.Context) {
	var query booksHomeQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		badRequestError(c, err)
		return
	}
	books, ok := s.catalogue(c)
	if !ok {
		return
	}
	languages := books.Languages()
	home := booksHomeResponse{
		Language:  booksLanguage(languages, query.Language),
		Languages: make([]bookLanguage, 0, len(languages)),
	}
	for _, one := range languages {
		home.Languages = append(home.Languages, bookLanguage{Code: one.Tag, Name: one.Name, Count: one.Count})
	}

	newest := books.Find(ztfbooks.Filter{Language: home.Language})
	free := books.Find(ztfbooks.Filter{Language: home.Language, Free: true})
	home.Featured = featuredBook(books, free, newest, time.Now())
	home.Newest = toCatalogBooks(books, newest[:min(booksInRow, len(newest))])
	home.Free = toCatalogBooks(books, free[:min(booksInRow, len(free))])
	home.Series, home.Topics = bookGroups(newest, home.Language)
	apiResponse(c, http.StatusOK, home)
}

// featuredBook: a free book with a cover and some words, another each day.
func featuredBook(books *ztfbooks.Catalogue, free, all []ztfbooks.Book, now time.Time) *catalogBook {
	for _, among := range [][]ztfbooks.Book{free, all} {
		var fit []ztfbooks.Book
		for _, book := range among {
			if coverOf(book) != "" && book.ShortDescription != "" {
				fit = append(fit, book)
			}
		}
		if len(fit) > 0 {
			// by number: a new book doesn't change the one of the day after
			slices.SortFunc(fit, func(a, b ztfbooks.Book) int { return cmp.Compare(a.ID, b.ID) })
			book := fit[int(now.Unix()/86400)%len(fit)]
			made := toCatalogBook(books, book)
			made.Description = book.ShortDescription
			return &made
		}
	}
	return nil
}

// bookGroups: the series of two books or more, with the covers of their first
// volumes, and the topics; the biggest first.
func bookGroups(books []ztfbooks.Book, language string) (series, topics []bookGroup) {
	type held struct {
		group bookGroup
		books []ztfbooks.Book
	}
	bySeries, byTopic := map[string]*held{}, map[string]*held{}
	put := func(groups map[string]*held, key, name string, book ztfbooks.Book) {
		if name == "" {
			return
		}
		if groups[key] == nil {
			groups[key] = &held{group: bookGroup{ID: key, Name: name, Covers: []string{}}}
		}
		groups[key].group.Count++
		groups[key].books = append(groups[key].books, book)
	}
	for _, book := range books {
		for _, one := range book.Series {
			put(bySeries, one.Key(), one.Name, book)
		}
		for _, one := range book.Topics {
			put(byTopic, one.Key(), topicName(one, language), book)
		}
	}
	for key, one := range bySeries {
		if one.group.Count < 2 {
			continue
		}
		slices.SortStableFunc(one.books, func(a, b ztfbooks.Book) int {
			first, _ := a.VolumeIn(key)
			second, _ := b.VolumeIn(key)
			return cmp.Compare(first, second)
		})
		for _, book := range one.books {
			if cover := coverOf(book); cover != "" && len(one.group.Covers) < seriesCovers {
				one.group.Covers = append(one.group.Covers, cover)
			}
		}
		series = append(series, one.group)
	}
	for _, one := range byTopic {
		topics = append(topics, one.group)
	}
	biggest := func(groups []bookGroup, most int) []bookGroup {
		slices.SortFunc(groups, func(a, b bookGroup) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		return append([]bookGroup{}, groups[:min(most, len(groups))]...)
	}
	return biggest(series, seriesInRow), biggest(topics, topicsShown)
}

type booksQuery struct {
	Search   string `form:"search" binding:"max=100"`
	Language string `form:"language" binding:"max=35"`
	Series   string `form:"series" binding:"max=200"`
	Topic    string `form:"topic" binding:"max=200"`
	Author   string `form:"author" binding:"max=200"`
	Free     bool   `form:"free"`
	Sort     string `form:"sort" binding:"omitempty,oneof=newest title"`
	Page     int    `form:"page" binding:"omitempty,min=1,max=10000"`
	Size     int    `form:"size" binding:"omitempty,min=1,max=100"`
}

// GET /v1/books?search=&language=&series=&topic=&author=&free=&sort=&page=&size=
func (s *Server) listBooks(c *gin.Context) {
	var query booksQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		badRequestError(c, err)
		return
	}
	books, ok := s.catalogue(c)
	if !ok {
		return
	}
	found := books.Find(ztfbooks.Filter{
		Search: query.Search, Language: query.Language, Series: query.Series, Topic: query.Topic,
		Author: query.Author, Free: query.Free, ByTitle: query.Sort == "title",
	})
	size := cmp.Or(query.Size, booksPageSize)
	from := min((max(query.Page, 1)-1)*size, len(found))
	to := min(from+size, len(found))
	paginatedApiResponse(c, http.StatusOK, toCatalogBooks(books, found[from:to]),
		MetaResponse{Total: int64(len(found)), Limit: int32(size), Offset: int32(from)})
}

// GET /v1/books/:id: a book, the others of its series in their order, the
// same book in other languages. 404 when it isn't in the catalogue any more.
func (s *Server) getBook(c *gin.Context) {
	books, ok := s.catalogue(c)
	if !ok {
		return
	}
	book, found := books.Book(c, c.Param("id"))
	if !found {
		resourceNotFoundError(c, "BOOK")
		return
	}
	made := bookDetailsResponse{Book: toCatalogBook(books, book), SameSeries: []catalogBook{}, Editions: []bookEdition{}}
	made.Book.Description = cmp.Or(book.Description, book.ShortDescription)
	if book.Cover != nil {
		made.Book.CoverURL = cmp.Or(book.Cover.Large, book.Cover.Medium)
	}
	for _, topic := range book.Topics {
		if name := topicName(topic, book.Language); name != "" {
			made.Book.Topics = append(made.Book.Topics, bookGroup{ID: topic.Key(), Name: name, Covers: []string{}})
		}
	}
	if len(book.Series) > 0 {
		for _, other := range books.Find(ztfbooks.Filter{Series: book.Series[0].Key()}) {
			if other.ID != book.ID {
				made.SameSeries = append(made.SameSeries, toCatalogBook(books, other))
			}
		}
	}
	for _, edition := range book.Editions {
		// only those the app can open
		if other, known := books.Known(edition.ID); known && other.Language != "" {
			made.Editions = append(made.Editions, bookEdition{
				ID: other.Key(), Title: other.Title, Language: other.Language, LanguageName: books.LanguageName(other.Language),
			})
		}
	}
	apiResponse(c, http.StatusOK, made)
}
