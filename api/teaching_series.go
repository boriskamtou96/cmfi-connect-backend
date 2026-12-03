package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/gin-gonic/gin"
)

// Les séries d'enseignements: « Les rencontres dynamiques quotidiennes avec
// Dieu », parties 1 à 10. Les admins les nomment, leur donnent une
// catégorie, un orateur et une pochette ; chaque message porte sa série et
// son numéro de partie, et la série s'écoute dans cet ordre.

type teachingSeriesResponse struct {
	ID           int64          `json:"id"`
	Title        string         `json:"title"`
	Slug         string         `json:"slug"`
	Description  string         `json:"description"`
	CategoryID   *int64         `json:"category_id"`
	CategoryName string         `json:"category_name"`
	CategorySlug string         `json:"category_slug"`
	SpeakerID    *int64         `json:"speaker_id"`
	SpeakerName  string         `json:"speaker_name"`
	Cover        *mediaResponse `json:"cover"`
	// published only in the apps; drafts too for the admins
	TeachingCount int32     `json:"teaching_count"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func toTeachingSeries(row db.ListTeachingSeriesRow, covers map[int64]mediaResponse) teachingSeriesResponse {
	response := teachingSeriesResponse{
		ID:            row.ID,
		Title:         row.Title,
		Slug:          row.Slug,
		Description:   row.Description,
		CategoryID:    nullInt64Ptr(row.CategoryID),
		CategoryName:  row.CategoryName.String,
		CategorySlug:  row.CategorySlug.String,
		SpeakerID:     nullInt64Ptr(row.SpeakerID),
		SpeakerName:   row.SpeakerName.String,
		TeachingCount: row.TeachingCount,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}
	if cover, ok := covers[row.CoverID.Int64]; ok && row.CoverID.Valid {
		response.Cover = &cover
	}
	return response
}

// teachingSeriesList: every series with its covers; [withDrafts] false for
// the apps (the empty ones are left out there).
func (s *Server) teachingSeriesList(c *gin.Context, withDrafts bool) ([]teachingSeriesResponse, error) {
	rows, err := s.store.ListTeachingSeries(c, withDrafts)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.CoverID.Int64)
	}
	covers, err := s.mediaByIDs(c, ids)
	if err != nil {
		return nil, err
	}
	series := make([]teachingSeriesResponse, 0, len(rows))
	for _, row := range rows {
		if !withDrafts && row.TeachingCount == 0 {
			continue
		}
		series = append(series, toTeachingSeries(row, covers))
	}
	return series, nil
}

// GET /v1/admin/teaching-series: every series, the latest first.
func (s *Server) adminListTeachingSeries(c *gin.Context) {
	series, err := s.teachingSeriesList(c, true)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, series)
}

func (s *Server) teachingSeriesByID(c *gin.Context, status int, id int64) {
	series, err := s.teachingSeriesList(c, true)
	if err != nil {
		internalServerError(c, err)
		return
	}
	for _, one := range series {
		if one.ID == id {
			apiResponse(c, status, one)
			return
		}
	}
	resourceNotFoundError(c, "teaching series")
}

type saveTeachingSeriesRequest struct {
	Title       string `json:"title"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	CategoryID  *int64 `json:"category_id"`
	SpeakerID   *int64 `json:"speaker_id"`
	CoverID     *int64 `json:"cover_id"`
}

// checkedTeachingSeries: the lengths, the category, the speaker and the
// cover; the slug given, else the one it had, else made from the title
// (made free with "-2", "-3"…).
func (s *Server) checkedTeachingSeries(c *gin.Context, req *saveTeachingSeriesRequest, id int64, currentSlug string) (string, sql.NullInt64, error) {
	var cover sql.NullInt64
	req.Title = strings.Join(strings.Fields(req.Title), " ")
	req.Description = strings.TrimSpace(req.Description)
	switch {
	case req.Title == "":
		return "", cover, errors.New("title is required")
	case utf8.RuneCountInString(req.Title) > 200:
		return "", cover, errors.New("title: 200 characters at most")
	case utf8.RuneCountInString(req.Description) > 4000:
		return "", cover, errors.New("description: 4000 characters at most")
	}
	if req.CategoryID != nil && *req.CategoryID != 0 {
		if _, err := s.store.GetTeachingCategory(c, *req.CategoryID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", cover, errors.New("category_id: unknown category")
			}
			return "", cover, err
		}
	}
	if req.SpeakerID != nil && *req.SpeakerID != 0 {
		if _, err := s.store.GetTeachingSpeaker(c, *req.SpeakerID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", cover, errors.New("speaker_id: unknown speaker")
			}
			return "", cover, err
		}
	}
	if req.CoverID != nil && *req.CoverID != 0 {
		rows, err := s.store.ListMediaByIDs(c, []int64{*req.CoverID})
		if err != nil {
			return "", cover, err
		}
		if len(rows) == 0 || !strings.HasPrefix(rows[0].ContentType, "image/") {
			return "", cover, errors.New("cover_id: not an image")
		}
		cover = sql.NullInt64{Int64: *req.CoverID, Valid: true}
	}
	slug := slugify(req.Slug)
	if slug == "" {
		slug = currentSlug
	}
	if slug != "" {
		if other, err := s.store.GetTeachingSeriesBySlug(c, slug); err == nil && other.ID != id {
			return "", cover, errors.New("a series with this slug already exists")
		}
		return slug, cover, nil
	}
	base := slugify(req.Title)
	if base == "" {
		base = "serie"
	}
	candidate := base
	for suffix := 2; suffix < 100; suffix++ {
		other, err := s.store.GetTeachingSeriesBySlug(c, candidate)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && other.ID == id) {
			return candidate, cover, nil
		}
		if err != nil {
			return "", cover, err
		}
		candidate = fmt.Sprintf("%s-%d", base, suffix)
	}
	return "", cover, errors.New("cannot find a free series slug")
}

// POST /v1/admin/teaching-series
func (s *Server) createTeachingSeries(c *gin.Context) {
	var req saveTeachingSeriesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	slug, cover, err := s.checkedTeachingSeries(c, &req, 0, "")
	if err != nil {
		badRequestError(c, err)
		return
	}
	row, err := s.store.CreateTeachingSeries(c, db.CreateTeachingSeriesParams{
		Title:       req.Title,
		Slug:        slug,
		Description: req.Description,
		CategoryID:  nullIDPtr(req.CategoryID),
		SpeakerID:   nullIDPtr(req.SpeakerID),
		CoverID:     cover,
	})
	if err != nil {
		if conflictFromDatabase(c, err, "this series already exists") {
			return
		}
		internalServerError(c, err)
		return
	}
	s.teachingSeriesByID(c, http.StatusCreated, row.ID)
}

// PUT /v1/admin/teaching-series/:id
func (s *Server) updateTeachingSeries(c *gin.Context) {
	var uri teachingURI
	if err := c.ShouldBindUri(&uri); err != nil {
		badRequestError(c, err)
		return
	}
	var req saveTeachingSeriesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequestError(c, err)
		return
	}
	before, err := s.store.GetTeachingSeries(c, uri.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "teaching series")
			return
		}
		internalServerError(c, err)
		return
	}
	slug, cover, err := s.checkedTeachingSeries(c, &req, uri.ID, before.Slug)
	if err != nil {
		badRequestError(c, err)
		return
	}
	if _, err := s.store.UpdateTeachingSeries(c, db.UpdateTeachingSeriesParams{
		ID:          uri.ID,
		Title:       req.Title,
		Slug:        slug,
		Description: req.Description,
		CategoryID:  nullIDPtr(req.CategoryID),
		SpeakerID:   nullIDPtr(req.SpeakerID),
		CoverID:     cover,
	}); err != nil {
		if conflictFromDatabase(c, err, "this series already exists") {
			return
		}
		internalServerError(c, err)
		return
	}
	s.teachingSeriesByID(c, http.StatusOK, uri.ID)
}

// DELETE /v1/admin/teaching-series/:id: only when no teaching is in it.
func (s *Server) deleteTeachingSeries(c *gin.Context) {
	var uri teachingURI
	if err := c.ShouldBindUri(&uri); err != nil {
		badRequestError(c, err)
		return
	}
	count, err := s.store.CountTeachingsInSeries(c, sql.NullInt64{Int64: uri.ID, Valid: true})
	if err != nil {
		internalServerError(c, err)
		return
	}
	if count > 0 {
		conflictError(c, errors.New("this series still has teachings"))
		return
	}
	if _, err := s.store.DeleteTeachingSeries(c, uri.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "teaching series")
			return
		}
		internalServerError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
