package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oleiade/goagain/internal/api"
	"github.com/oleiade/goagain/internal/data"
	"github.com/oleiade/goagain/internal/observability"
)

func TestContentVersion(t *testing.T) {
	store, err := data.NewStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	router := api.NewRouter(ctx, store, observability.DiscardLogger(), nil, observability.Config{})

	get := func(path, ifNoneMatch string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept", "application/json")
		if ifNoneMatch != "" {
			r.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	for _, path := range []string{"/", "/health"} {
		var body struct {
			Data data.Version `json:"data"`
		}
		if err := json.Unmarshal(get(path, "").Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		if body.Data != store.Version {
			t.Errorf("GET %s data = %+v, want %+v", path, body.Data, store.Version)
		}
	}

	etag := get("/v1/sets", "").Header().Get("ETag")
	if etag == "" {
		t.Fatal("GET /v1/sets has no ETag")
	}

	tests := []struct {
		name, path, ifNoneMatch string
		want                    int
	}{
		{"same tag", "/v1/sets", etag, http.StatusNotModified},
		{"strong form of the tag", "/v1/sets", etag[len("W/"):], http.StatusNotModified},
		{"tag in a list", "/v1/sets", `"old", ` + etag, http.StatusNotModified},
		{"wildcard", "/v1/sets", "*", http.StatusNotModified},
		{"stale tag", "/v1/sets", `W/"old"`, http.StatusOK},
		{"unknown card stays a 404", "/v1/cards/no-such-card", etag, http.StatusNotFound},
		{"bad filter stays a 400", "/v1/cards?legal_in=nope", etag, http.StatusBadRequest},
		{"health is never conditional", "/health", etag, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := get(tt.path, tt.ifNoneMatch)
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d", w.Code, tt.want)
			}
			if empty := w.Body.Len() == 0; empty != (tt.want == http.StatusNotModified) {
				t.Errorf("status %d with a %d byte body", w.Code, w.Body.Len())
			}
			if tt.want >= 400 && w.Header().Get("ETag") != "" {
				t.Error("error response carries an ETag")
			}
		})
	}
}
