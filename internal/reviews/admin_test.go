package reviews_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestAdminReviews(t *testing.T) {
	e := newEnv(t)
	staff := e.caller()
	plain := e.review(t, e.caller(), `{"rating":2,"comment":"Kasar"}`)
	require.Equal(t, http.StatusCreated, web.Upload(t, e.h, e.caller(), e.path, map[string]string{"rating": "5"}, web.File{Field: "photos", Name: "a.jpg", Content: mediafixture.JPEG(9, 9)}).Status)

	list := func(c web.Caller, query string) web.Response {
		res := web.Do(t, e.h, c, http.MethodGet, "/admin/reviews"+query, "")
		require.Equal(t, http.StatusOK, res.Status, res.Raw)
		return res
	}
	all := list(staff, "?limit=1&page=2")
	require.Equal(t, 2.0, all.Get(t, "pagination", "totalItems"))
	require.Equal(t, plain, all.Get(t, "data", 0, "id"))
	require.NotEmpty(t, all.Get(t, "data", 0, "customer", "name"))
	require.Len(t, list(staff, "?rating=5").Get(t, "data"), 1)
	require.Len(t, list(staff, "?withPhotos=true").Get(t, "data", 0, "photos"), 1)
	require.Equal(t, []any{}, list(staff, "?rating=1").Get(t, "data"))
	require.Equal(t, http.StatusBadRequest, web.Do(t, e.h, staff, http.MethodGet, "/admin/reviews?rating=9", "").Status)

	other := staff
	other.Tenant = e.d.Tenant()
	require.Equal(t, []any{}, list(other, "").Get(t, "data"))
	require.Equal(t, http.StatusNotFound, web.Do(t, e.h, other, http.MethodDelete, "/admin/reviews/"+plain, "").Status)
	require.Equal(t, http.StatusNoContent, web.Do(t, e.h, staff, http.MethodDelete, "/admin/reviews/"+plain, "").Status)
	require.Equal(t, http.StatusNotFound, web.Do(t, e.h, staff, http.MethodDelete, "/admin/reviews/"+plain, "").Status)
	require.Len(t, list(staff, "").Get(t, "data"), 1)
}
