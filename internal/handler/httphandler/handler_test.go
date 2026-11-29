package httphandler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"movieservice/internal/domain"
)

type fakeUC struct {
	movies []domain.Movie
	err    error
}

func (f fakeUC) LoadMovies(context.Context, int, int) ([]domain.Movie, error) {
	return f.movies, f.err
}

func (f fakeUC) GetLastMovie(context.Context) (domain.Movie, error) {
	return domain.Movie{ID: 7, Title: "Last"}, f.err
}

func (f fakeUC) Search(context.Context, string) ([]domain.Movie, error) {
	return f.movies, f.err
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestLoadMoviesBadParams(t *testing.T) {
	h := NewRouter(fakeUC{})

	if rec := get(h, "/load-movies?from=abc&to=3"); rec.Code != http.StatusBadRequest {
		t.Fatalf("from=abc: ожидали 400, получили %d", rec.Code)
	}
	if rec := get(h, "/load-movies?to=3"); rec.Code != http.StatusBadRequest {
		t.Fatalf("нет from: ожидали 400, получили %d", rec.Code)
	}
}

func TestLoadMoviesInvalidRangeFromUseCase(t *testing.T) {
	h := NewRouter(fakeUC{err: domain.ErrInvalidRange})

	if rec := get(h, "/load-movies?from=5&to=1"); rec.Code != http.StatusBadRequest {
		t.Fatalf("ожидали 400, получили %d", rec.Code)
	}
}

func TestLoadMoviesPartial(t *testing.T) {
	h := NewRouter(fakeUC{
		movies: []domain.Movie{{ID: 1, Title: "A"}},
		err: &domain.PartialLoadError{Failures: []domain.LoadFailure{
			{ID: 2, Err: domain.ErrNotFound},
		}},
	})

	rec := get(h, "/load-movies?from=1&to=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("ожидали 200, получили %d", rec.Code)
	}
	if rec.Header().Get("X-Failed-Count") != "1" {
		t.Fatalf("ожидали X-Failed-Count=1, получили %q", rec.Header().Get("X-Failed-Count"))
	}

	var items []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("ожидали 2 элемента, получили %d", len(items))
	}
	if _, ok := items[1]["error"]; !ok {
		t.Fatalf("у второго элемента должно быть поле error: %v", items[1])
	}
}

func TestLastMovieNotFound(t *testing.T) {
	h := NewRouter(fakeUC{err: domain.ErrNotFound})

	if rec := get(h, "/last-movie"); rec.Code != http.StatusNotFound {
		t.Fatalf("ожидали 404, получили %d", rec.Code)
	}
}

func TestSwaggerAvailable(t *testing.T) {
	h := NewRouter(fakeUC{})

	if rec := get(h, "/swagger/index.html"); rec.Code != http.StatusOK {
		t.Fatalf("ожидали 200, получили %d", rec.Code)
	}
	if rec := get(h, "/swagger/openapi.json"); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("openapi.json не отдаётся: код %d", rec.Code)
	}
}

func TestStorageErrorIs500(t *testing.T) {
	h := NewRouter(fakeUC{err: errors.New("база недоступна")})

	if rec := get(h, "/last-movie"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("ожидали 500, получили %d", rec.Code)
	}
}

func TestSearchInvalidQuery(t *testing.T) {
	h := NewRouter(fakeUC{err: domain.ErrInvalidQuery})

	for _, target := range []string{"/search", "/search?q=", "/search?q=%20%20"} {
		rec := get(h, target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: ожидали 400, получили %d", target, rec.Code)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
			t.Fatalf("%s: ожидали непустое описание ошибки, получили %q", target, rec.Body.String())
		}
	}
}

func TestSearchReturnsAllFields(t *testing.T) {
	h := NewRouter(fakeUC{movies: []domain.Movie{
		{ID: 1, Title: "Solaris", Year: 1972, Director: "Andrei Tarkovsky"},
		{ID: 2, Title: "", Year: 0, Director: ""},
	}})

	rec := get(h, "/search?q=solaris")
	if rec.Code != http.StatusOK {
		t.Fatalf("ожидали 200, получили %d", rec.Code)
	}
	var items []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("ожидали 2 элемента, получили %d", len(items))
	}
	for _, it := range items {
		for _, field := range []string{"id", "title", "year", "director"} {
			if _, ok := it[field]; !ok {
				t.Fatalf("в ответе нет поля %q: %v", field, it)
			}
		}
	}
}

func TestSearchNoMatchesIsEmptyArray(t *testing.T) {
	h := NewRouter(fakeUC{})

	rec := get(h, "/search?q=nothing")
	if rec.Code != http.StatusOK {
		t.Fatalf("ожидали 200, получили %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Fatalf("ожидали [], получили %s", got)
	}
}

func TestSearchInternalError(t *testing.T) {
	h := NewRouter(fakeUC{err: errors.New("redis недоступен")})

	if rec := get(h, "/search?q=x"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("ожидали 500, получили %d", rec.Code)
	}
}
