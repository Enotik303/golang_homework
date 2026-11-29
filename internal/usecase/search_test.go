package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"movieservice/internal/domain"
)


type fakeIndex struct {
	mu       sync.Mutex
	words    map[string][]int
	replaced int
	err      error
}

func newFakeIndex() *fakeIndex { return &fakeIndex{words: map[string][]int{}} }

func (f *fakeIndex) ReplaceIndex(_ context.Context, index map[string][]int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.words = index
	f.replaced++
	return nil
}

func (f *fakeIndex) IDsByWords(_ context.Context, words []string) ([][]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make([][]int, len(words))
	for i, w := range words {
		out[i] = append([]int(nil), f.words[w]...)
	}
	return out, nil
}

type fakeCache struct {
	mu      sync.Mutex
	data    map[string][]domain.Movie
	ttls    map[string]time.Duration
	sets    int
	flushed int
}

func newFakeCache() *fakeCache {
	return &fakeCache{data: map[string][]domain.Movie{}, ttls: map[string]time.Duration{}}
}

func (c *fakeCache) GetCache(_ context.Context, key string) ([]domain.Movie, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.data[key]
	return m, ok, nil
}

func (c *fakeCache) SetCache(_ context.Context, key string, movies []domain.Movie, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[key] = movies
	c.ttls[key] = ttl
	c.sets++
	return nil
}

func (c *fakeCache) FlushCache(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = map[string][]domain.Movie{}
	c.flushed++
	return nil
}


func catalog() *fakeRepo {
	return newFakeRepo(
		domain.Movie{ID: 1, Title: "Solaris", Year: 1972, Director: "Andrei Tarkovsky"},
		domain.Movie{ID: 2, Title: "Stalker", Year: 1979, Director: "Andrei Tarkovsky"},
		domain.Movie{ID: 3, Title: "Andrei Rublev", Year: 1966, Director: "Andrei Tarkovsky"},
		domain.Movie{ID: 4, Title: "Solaris", Year: 2002, Director: "Steven Soderbergh"},
		domain.Movie{ID: 5, Title: "Mirror 2", Year: 1975, Director: "Andrei Tarkovsky"},
	)
}

func searchService(t *testing.T, repo *fakeRepo) (*Service, *fakeIndex, *fakeCache) {
	t.Helper()
	index, cache := newFakeIndex(), newFakeCache()
	uc := NewService(fakeProvider{}, repo, index, cache, 2)
	if err := uc.RebuildSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	return uc, index, cache
}

func movieIDs(ms []domain.Movie) string {
	ids := make([]int, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	sort.Ints(ids)
	return fmt.Sprint(ids)
}


func TestTokenize(t *testing.T) {
	cases := map[string]string{
		"Solaris":                 "[solaris]",
		"Andrei  Tarkovsky":       "[andrei tarkovsky]",
		"Mirror-2, (1975)!":       "[mirror 2 1975]",
		"Тарковский Андрей":       "[тарковский андрей]",
		"  ...  ":                 "[]",
		"O'Brien":                 "[o brien]",
		"SOLARIS solaris Solaris": "[solaris solaris solaris]",
	}
	for in, want := range cases {
		if got := fmt.Sprint(Tokenize(in)); got != want {
			t.Errorf("Tokenize(%q) = %s, ожидали %s", in, got, want)
		}
	}
	if got := fmt.Sprint(uniqueTokens("Solaris SOLARIS solaris")); got != "[solaris]" {
		t.Errorf("uniqueTokens: ожидали [solaris], получили %s", got)
	}
}


func TestRebuildIndexCoversTitleAndDirector(t *testing.T) {
	_, index, _ := searchService(t, catalog())

	if got := fmt.Sprint(index.words["solaris"]); got != "[1 4]" {
		t.Errorf("solaris: ожидали [1 4], получили %s", got)
	}
	if got := fmt.Sprint(index.words["tarkovsky"]); got != "[1 2 3 5]" {
		t.Errorf("tarkovsky: ожидали [1 2 3 5], получили %s", got)
	}
	count := 0
	for _, id := range index.words["andrei"] {
		if id == 3 {
			count++
		}
	}
	if count != 1 {
		t.Errorf("id 3 в слове andrei должен быть один раз, получили %d", count)
	}
}

func TestRebuildIndexIsIdempotentAndFlushesCache(t *testing.T) {
	uc, index, cache := searchService(t, catalog())
	cache.data["old"] = nil

	before := fmt.Sprint(index.words["tarkovsky"])
	if err := uc.RebuildSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := fmt.Sprint(index.words["tarkovsky"]); after != before {
		t.Fatalf("повторная индексация изменила результат: %s -> %s", before, after)
	}
	if _, ok := cache.data["old"]; ok {
		t.Fatal("кэш должен сбрасываться при построении индекса")
	}
	if cache.flushed != 2 {
		t.Fatalf("ожидали 2 сброса кэша (два построения), получили %d", cache.flushed)
	}
}

func TestRebuildIndexRepoError(t *testing.T) {
	repo := catalog()
	repo.getErr = errors.New("база недоступна")
	uc := NewService(fakeProvider{}, repo, newFakeIndex(), newFakeCache(), 2)

	if err := uc.RebuildSearchIndex(context.Background()); err == nil {
		t.Fatal("ожидали ошибку")
	}
}


func TestSearchByTitleAndDirectorCaseInsensitive(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	cases := map[string]string{
		"Solaris":    "[1 4]",
		"SOLARIS":    "[1 4]",
		"Tarkovsky":  "[1 2 3 5]",
		"andrei":     "[1 2 3 5]",
		"Stalker":    "[2]",
		"soderbergh": "[4]",
	}
	for q, want := range cases {
		got, err := uc.Search(context.Background(), q)
		if err != nil {
			t.Fatalf("q=%q: %v", q, err)
		}
		if movieIDs(got) != want {
			t.Errorf("q=%q: ожидали %s, получили %s", q, want, movieIDs(got))
		}
	}
}

func TestSearchMultipleWordsIsAND(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	got, err := uc.Search(context.Background(), "solaris tarkovsky")
	if err != nil {
		t.Fatal(err)
	}
	if movieIDs(got) != "[1]" {
		t.Fatalf("ожидали только фильм 1, получили %s", movieIDs(got))
	}

	got, _ = uc.Search(context.Background(), "rublev tarkovsky")
	if movieIDs(got) != "[3]" {
		t.Fatalf("ожидали [3], получили %s", movieIDs(got))
	}
}

func TestSearchWholeWordsOnly(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	got, err := uc.Search(context.Background(), "solar")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("поиск по подстроке не нужен, получили %s", movieIDs(got))
	}
}

func TestSearchNoMatchesReturnsEmptyNotNil(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	got, err := uc.Search(context.Background(), "nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("ожидали пустой непустой-nil срез, получили %#v", got)
	}

	got, err = uc.Search(context.Background(), "!!!")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("ожидали ([], nil), получили (%#v, %v)", got, err)
	}
}

func TestSearchInvalidQuery(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	for _, q := range []string{"", "   ", "\t\n"} {
		_, err := uc.Search(context.Background(), q)
		if !errors.Is(err, domain.ErrInvalidQuery) {
			t.Errorf("q=%q: ожидали ErrInvalidQuery, получили %v", q, err)
		}
	}
}

func TestSearchTrimsSpaces(t *testing.T) {
	uc, _, _ := searchService(t, catalog())

	got, err := uc.Search(context.Background(), "   Stalker  ")
	if err != nil || movieIDs(got) != "[2]" {
		t.Fatalf("ожидали [2], получили %s, err=%v", movieIDs(got), err)
	}
}


func TestSearchCachesWithOneHourTTL(t *testing.T) {
	uc, _, cache := searchService(t, catalog())

	if _, err := uc.Search(context.Background(), "Solaris"); err != nil {
		t.Fatal(err)
	}
	if cache.sets != 1 {
		t.Fatalf("ожидали 1 запись в кэш, получили %d", cache.sets)
	}
	for k, ttl := range cache.ttls {
		if ttl != 3600*time.Second {
			t.Errorf("ключ %q: TTL %v, ожидали 3600s", k, ttl)
		}
	}
}

func TestSearchServedFromCacheWithoutPostgres(t *testing.T) {
	repo := catalog()
	uc, _, _ := searchService(t, repo)

	first, err := uc.Search(context.Background(), "Solaris")
	if err != nil {
		t.Fatal(err)
	}
	calls := repo.byIDCalls

	repo.getErr = errors.New("postgres недоступен")

	second, err := uc.Search(context.Background(), "Solaris")
	if err != nil {
		t.Fatalf("ответ должен браться из кэша, получили ошибку %v", err)
	}
	if repo.byIDCalls != calls {
		t.Fatal("при попадании в кэш PostgreSQL читаться не должен")
	}
	if movieIDs(first) != movieIDs(second) {
		t.Fatalf("ответы различаются: %s и %s", movieIDs(first), movieIDs(second))
	}
}

func TestSearchDifferentQueriesDifferentKeys(t *testing.T) {
	uc, _, cache := searchService(t, catalog())

	for _, q := range []string{"Solaris", "Stalker", "solaris tarkovsky"} {
		if _, err := uc.Search(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if len(cache.data) != 3 {
		t.Fatalf("ожидали 3 разных ключа, получили %d", len(cache.data))
	}
}

func TestSearchErrorsAreNotCached(t *testing.T) {
	repo := catalog()
	uc, index, cache := searchService(t, repo)

	repo.getErr = errors.New("postgres недоступен")
	if _, err := uc.Search(context.Background(), "Solaris"); err == nil {
		t.Fatal("ожидали ошибку")
	}
	repo.getErr = nil
	index.err = errors.New("redis недоступен")
	if _, err := uc.Search(context.Background(), "Stalker"); err == nil {
		t.Fatal("ожидали ошибку")
	}
	if _, err := uc.Search(context.Background(), " "); err == nil {
		t.Fatal("ожидали ошибку")
	}

	if cache.sets != 0 {
		t.Fatalf("ошибки кэшироваться не должны, записей: %d", cache.sets)
	}
}

func TestSearchSeesNewMoviesAfterRebuild(t *testing.T) {
	repo := catalog()
	uc, _, _ := searchService(t, repo)

	if got, _ := uc.Search(context.Background(), "Zerkalo"); len(got) != 0 {
		t.Fatalf("фильма ещё нет, получили %s", movieIDs(got))
	}

	_ = repo.SaveMovies(context.Background(), []domain.Movie{{ID: 6, Title: "Zerkalo", Year: 1975, Director: "Andrei Tarkovsky"}})
	if err := uc.RebuildSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}

	got, err := uc.Search(context.Background(), "Zerkalo")
	if err != nil || movieIDs(got) != "[6]" {
		t.Fatalf("ожидали [6], получили %s, err=%v", movieIDs(got), err)
	}
}

func TestIntersect(t *testing.T) {
	cases := []struct {
		in   [][]int
		want string
	}{
		{nil, "[]"},
		{[][]int{{3, 1, 2}}, "[1 2 3]"},
		{[][]int{{1, 2, 3}, {2, 3, 4}}, "[2 3]"},
		{[][]int{{1, 2}, {3, 4}}, "[]"},
		{[][]int{{1, 2, 3}, {2, 3}, {3}}, "[3]"},
		{[][]int{{1, 1, 2}, {1}}, "[1]"},
	}
	for _, tc := range cases {
		got := intersect(tc.in)
		if got == nil {
			got = []int{}
		}
		if fmt.Sprint(got) != tc.want {
			t.Errorf("intersect(%v) = %v, ожидали %s", tc.in, got, tc.want)
		}
	}
}
