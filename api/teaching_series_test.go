package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestASeriesIsHeardInTheOrderOfItsParts(t *testing.T) {
	router := newTestRouter(t)
	admin := staffAdmin(t, router)
	member := registerMember(t, router, nil)

	created := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-categories",
		map[string]any{"name": "Rencontres " + uniqueName()})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	category := decode[adminTeachingCategoryResponse](t, created)

	title := "Les rencontres dynamiques " + uniqueName()
	madeSeries := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-series", map[string]any{
		"title": title, "category_id": category.ID, "description": "Dix semaines",
	})
	require.Equal(t, http.StatusCreated, madeSeries.Code, madeSeries.Body.String())
	series := decode[teachingSeriesResponse](t, madeSeries)
	require.Contains(t, series.Slug, "les-rencontres-dynamiques")
	require.Equal(t, category.Slug, series.CategorySlug)
	t.Cleanup(func() {
		send(t, router, http.MethodDelete, admin.Token, fmt.Sprintf("/v1/admin/teaching-series/%d", series.ID), nil)
	})

	// a second series of the same title gets a free slug
	twin := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-series", map[string]any{"title": title})
	require.Equal(t, http.StatusCreated, twin.Code, twin.Body.String())
	twinSeries := decode[teachingSeriesResponse](t, twin)
	require.NotEqual(t, series.Slug, twinSeries.Slug)
	require.Equal(t, http.StatusNoContent,
		send(t, router, http.MethodDelete, admin.Token, fmt.Sprintf("/v1/admin/teaching-series/%d", twinSeries.ID), nil).Code)

	audio := decode[teachingAudioResponse](t, uploadAudio(t, router, admin.Token, "partie.mp3", mp3Bytes))
	// sent out of order, without a category: they take the series' one
	var parts []teachingResponse
	for _, number := range []int{3, 1, 2} {
		parts = append(parts, createTeachingFor(t, router, admin.Token, map[string]any{
			"title": fmt.Sprintf("Partie %d", number), "series_id": series.ID, "part_number": number,
			"published": true, "audio_id": audio.ID,
		}))
	}
	require.Equal(t, category.Name, parts[0].Category)
	require.NotNil(t, parts[0].Series)
	require.Equal(t, series.Slug, parts[0].Series.Slug)
	require.Equal(t, int32(3), *parts[0].PartNumber)

	// by its slug: the parts in order
	listed := listedTeachings(t, router, member.Token, "?series="+series.Slug)
	require.Equal(t, int64(3), listed.Meta.Total)
	require.Equal(t, []string{"Partie 1", "Partie 2", "Partie 3"},
		[]string{listed.Content[0].Title, listed.Content[1].Title, listed.Content[2].Title})
	require.Equal(t, int64(3), listedTeachings(t, router, member.Token,
		fmt.Sprintf("?series_id=%d", series.ID)).Meta.Total)
	// an unknown series answers nothing
	require.Equal(t, int64(0), listedTeachings(t, router, member.Token, "?series=pas-une-serie").Meta.Total)
	// the title of the series is searched
	require.Equal(t, int64(3), listedTeachings(t, router, member.Token,
		"?search="+url.QueryEscape(title)).Meta.Total)

	// the facets name it, with its messages
	facets := send(t, router, http.MethodGet, member.Token, "/v1/teachings/facets", nil)
	require.Equal(t, http.StatusOK, facets.Code)
	var found *teachingSeriesResponse
	for _, one := range decode[teachingFacetsResponse](t, facets).Series {
		if one.ID == series.ID {
			found = &one
		}
	}
	require.NotNil(t, found)
	require.Equal(t, int32(3), found.TeachingCount)

	// renamed: still found by its new title
	renamed := send(t, router, http.MethodPut, admin.Token, fmt.Sprintf("/v1/admin/teaching-series/%d", series.ID),
		map[string]any{"title": title + " bis", "category_id": category.ID})
	require.Equal(t, http.StatusOK, renamed.Code, renamed.Body.String())
	require.Equal(t, series.Slug, decode[teachingSeriesResponse](t, renamed).Slug)
	require.Equal(t, int64(3), listedTeachings(t, router, member.Token,
		"?search="+url.QueryEscape(title+" bis")).Meta.Total)

	// a series with messages can't be deleted
	require.Equal(t, http.StatusConflict,
		send(t, router, http.MethodDelete, admin.Token, fmt.Sprintf("/v1/admin/teaching-series/%d", series.ID), nil).Code)
	for _, part := range parts {
		send(t, router, http.MethodDelete, admin.Token, fmt.Sprintf("/v1/admin/teachings/%d", part.ID), nil)
	}
}
