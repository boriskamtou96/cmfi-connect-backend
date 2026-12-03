package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// A course of the UMPJ held every year: its editions say whose course it is.
func TestAnEditionOfASubCategoryNamesItsParent(t *testing.T) {
	router := newTestRouter(t)
	admin := staffAdmin(t, router)

	newCategory := func(body map[string]any) adminTeachingCategoryResponse {
		created := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-categories", body)
		require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
		return decode[adminTeachingCategoryResponse](t, created)
	}
	parent := newCategory(map[string]any{"name": "UMPJ " + uniqueName(), "annual": true})
	praise := newCategory(map[string]any{"name": "Louange " + uniqueName(), "parent_id": parent.ID, "annual": true})
	label := parent.Name + " · " + praise.Name

	created := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-editions",
		map[string]any{"category_id": praise.ID, "year": 2025})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	edition := decode[teachingEditionResponse](t, created)
	require.Equal(t, label+" 2025", edition.Title)
	require.Equal(t, label, edition.CategoryName)

	listed := send(t, router, http.MethodGet, admin.Token, "/v1/admin/teaching-editions", nil)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	var found *teachingEditionResponse
	for _, one := range decode[[]teachingEditionResponse](t, listed) {
		if one.ID == edition.ID {
			found = &one
		}
	}
	require.NotNil(t, found)
	require.Equal(t, label, found.CategoryName)

	// a main category keeps its name alone
	camp := newCategory(map[string]any{"name": "Camp " + uniqueName(), "annual": true})
	plain := send(t, router, http.MethodPost, admin.Token, "/v1/admin/teaching-editions",
		map[string]any{"category_id": camp.ID, "year": 2026})
	require.Equal(t, http.StatusCreated, plain.Code, plain.Body.String())
	require.Equal(t, camp.Name+" 2026", decode[teachingEditionResponse](t, plain).Title)
}
