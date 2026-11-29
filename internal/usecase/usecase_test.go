package usecase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"movieservice/internal/domain"
)


type fakeProvider struct {
	last   int
	failID map[int]error
	calls  *atomic.Int64
}

func (f fakeProvider) GetMovie(_ context.Context, id int) (domain.Movie, error) {
	if f.calls != nil {
		f.calls.Add(1)
	}
	if err, ok := f.failID[id]; ok {
		return domain.Movie{}, err
	}
	if id < 1 || id > f.last {
		return domain.Movie{}, domain.ErrNotFound
	}
	return domain.Movie{ID: id, Title: fmt.Sprintf("Movie %d", id)}, nil
}

type flakyProvider struct {
	last      int
	failTimes int
	mu        sync.Mutex
	attempts  map[int]int
}

func (f *flakyProvider) GetMovie(_ context.Context, id int) (domain.Movie, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > f.last {
		return domain.Movie{}, domain.ErrNotFound
	}
	f.attempts[id]++
	if f.attempts[id] <= f.failTimes {
		return domain.Movie{}, domain.ErrRateLimited
	}
	return domain.Movie{ID: id, Title: fmt.Sprintf("Movie %d", id)}, nil
}


type fakeRepo struct {
	mu        sync.Mutex
	data      map[int]domain.Movie
	saved     int 
	getErr    error
	byIDCalls int 
}

func newFakeRepo(movies ...domain.Movie) *fakeRepo {
	r := &fakeRepo{data: make(map[int]domain.Movie)}
	for _, m := range movies {
		r.data[m.ID] = m
	}
	return r
}

func (r *fakeRepo) SaveMovies(_ context.Context, movies []domain.Movie) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range movies {
		if _, ok := r.data[m.ID]; ok {
			continue 
		}
		r.data[m.ID] = m
		r.saved++
	}
	return nil
}

func (r *fakeRepo) GetExistingIDs(context.Context) (map[int]struct{}, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make(map[int]struct{}, len(r.data))
	for id := range r.data {
		ids[id] = struct{}{}
	}
	return ids, nil
}

func (r *fakeRepo) GetMoviesByRange(_ context.Context, from, to int) ([]domain.Movie, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	var out []domain.Movie
	for id, m := range r.data {
		if id >= from && id <= to {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (r *fakeRepo) GetLastMovie(context.Context) (domain.Movie, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.data) == 0 {
		return domain.Movie{}, domain.ErrNotFound
	}
	var last domain.Movie
	for id, m := range r.data {
		if id > last.ID {
			last = m
		}
	}
	return last, nil
}

func movies(ids ...int) []domain.Movie {
	out := make([]domain.Movie, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.Movie{ID: id, Title: fmt.Sprintf("Movie %d", id)})
	}
	return out
}


func TestGetLastMovieFromRepo(t *testing.T) {
	uc := newTestService(fakeProvider{last: 100}, newFakeRepo(movies(1, 2, 37)...), 4)

	m, err := uc.GetLastMovie(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != 37 {
		t.Fatalf("ожидали 37, получили %d", m.ID)
	}
}

func TestGetLastMovieEmptyDB(t *testing.T) {
	uc := newTestService(fakeProvider{last: 100}, newFakeRepo(), 4)

	_, err := uc.GetLastMovie(context.Background())
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ожидали ErrNotFound, получили %v", err)
	}
}

func TestLoadMoviesSortedByIDAndDoesNotCallStand(t *testing.T) {
	var calls atomic.Int64
	uc := newTestService(fakeProvider{last: 10, calls: &calls}, newFakeRepo(movies(1, 2, 3, 4, 5, 6, 7, 8, 9, 10)...), 3)

	got, err := uc.LoadMovies(context.Background(), 3, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("ожидали 5 фильмов, получили %d", len(got))
	}
	for i, m := range got {
		if m.ID != 3+i {
			t.Fatalf("фильмы не по порядку: позиция %d, id %d", i, m.ID)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("LoadMovies не должен ходить на стенд, обращений: %d", calls.Load())
	}
}

func TestLoadMoviesPartial(t *testing.T) {
	uc := newTestService(fakeProvider{}, newFakeRepo(movies(1, 2, 3)...), 2)

	got, err := uc.LoadMovies(context.Background(), 2, 5)

	var partial *domain.PartialLoadError
	if !errors.As(err, &partial) {
		t.Fatalf("ожидали *PartialLoadError, получили %v", err)
	}
	if len(got) != 2 || len(partial.Failures) != 2 {
		t.Fatalf("ожидали 2 фильма и 2 ошибки, получили %d и %d", len(got), len(partial.Failures))
	}
	if partial.Failures[0].ID != 4 || partial.Failures[1].ID != 5 {
		t.Fatalf("ожидали ошибки для id 4 и 5, получили %+v", partial.Failures)
	}
	if !errors.Is(partial.Failures[0].Err, domain.ErrNotFound) {
		t.Fatalf("ожидали ErrNotFound, получили %v", partial.Failures[0].Err)
	}
}

func TestLoadMoviesAllMissing(t *testing.T) {
	uc := newTestService(fakeProvider{}, newFakeRepo(movies(1, 2, 3)...), 2)

	got, err := uc.LoadMovies(context.Background(), 10, 12)
	if got != nil || !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ожидали (nil, ErrNotFound), получили (%v, %v)", got, err)
	}
}

func TestLoadMoviesInvalidRange(t *testing.T) {
	uc := newTestService(fakeProvider{}, newFakeRepo(movies(1, 2, 3)...), 2)

	for _, tc := range [][2]int{{5, 2}, {0, 3}, {-1, 3}, {1, MaxRange + 1}} {
		_, err := uc.LoadMovies(context.Background(), tc[0], tc[1])
		if !errors.Is(err, domain.ErrInvalidRange) {
			t.Errorf("from=%d to=%d: ожидали ErrInvalidRange, получили %v", tc[0], tc[1], err)
		}
	}
}

func TestLoadMoviesRepoError(t *testing.T) {
	boom := errors.New("база недоступна")
	repo := newFakeRepo()
	repo.getErr = boom
	uc := newTestService(fakeProvider{}, repo, 2)

	_, err := uc.LoadMovies(context.Background(), 1, 3)
	if !errors.Is(err, boom) {
		t.Fatalf("ожидали ошибку БД, получили %v", err)
	}
}

func TestLoadMoviesMaxIntRange(t *testing.T) {
	uc := newTestService(fakeProvider{}, newFakeRepo(movies(math.MaxInt)...), 2)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	got, err := uc.LoadMovies(ctx, math.MaxInt, math.MaxInt)
	if err != nil {
		t.Fatalf("не ожидали ошибку, получили %v", err)
	}
	if len(got) != 1 || got[0].ID != math.MaxInt {
		t.Fatalf("ожидали фильм с ID=%d, получили %+v", math.MaxInt, got)
	}
}

func ids(ms map[int]domain.Movie) []int {
	out := make([]int, 0, len(ms))
	for id := range ms {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

func TestSyncDownloadsOnlyMissing(t *testing.T) {
	repo := newFakeRepo(movies(1, 2)...)
	uc := newTestService(fakeProvider{last: 5}, repo, 3)

	if err := uc.SyncMovies(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ids(repo.data); fmt.Sprint(got) != "[1 2 3 4 5]" {
		t.Fatalf("ожидали id 1..5 в БД, получили %v", got)
	}
	if repo.saved != 3 {
		t.Fatalf("ожидали 3 новых фильма (3,4,5), сохранено %d", repo.saved)
	}
}

func TestSyncIsIdempotent(t *testing.T) {
	repo := newFakeRepo()
	uc := newTestService(fakeProvider{last: 20}, repo, 4)

	for i := 0; i < 2; i++ {
		if err := uc.SyncMovies(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.data) != 20 || repo.saved != 20 {
		t.Fatalf("ожидали 20 фильмов без дублей, в БД %d, сохранено %d", len(repo.data), repo.saved)
	}
}

func TestSyncSkipsGapsOnStand(t *testing.T) {
	repo := newFakeRepo()
	uc := newTestService(fakeProvider{last: 5, failID: map[int]error{2: domain.ErrNotFound}}, repo, 2)

	if err := uc.SyncMovies(context.Background()); err != nil {
		t.Fatalf("дырка в нумерации не должна быть ошибкой, получили %v", err)
	}
	if got := ids(repo.data); fmt.Sprint(got) != "[1 3 4 5]" {
		t.Fatalf("ожидали [1 3 4 5], получили %v", got)
	}
}

func TestSyncReportsFailuresButSavesRest(t *testing.T) {
	repo := newFakeRepo()
	uc := newTestService(fakeProvider{last: 5, failID: map[int]error{2: domain.ErrUpstream}}, repo, 2)

	err := uc.SyncMovies(context.Background())

	var partial *domain.PartialLoadError
	if !errors.As(err, &partial) || len(partial.Failures) != 1 || partial.Failures[0].ID != 2 {
		t.Fatalf("ожидали PartialLoadError по id 2, получили %v", err)
	}
	if got := ids(repo.data); fmt.Sprint(got) != "[1 3 4 5]" {
		t.Fatalf("успешные фильмы должны сохраниться, получили %v", got)
	}
}

func TestSyncRetriesRateLimit(t *testing.T) {
	repo := newFakeRepo()
	provider := &flakyProvider{last: 4, failTimes: 2, attempts: map[int]int{}}
	uc := newTestService(provider, repo, 2)
	uc.retryDelay = time.Millisecond

	if err := uc.SyncMovies(context.Background()); err != nil {
		t.Fatalf("после ретраев ошибок быть не должно, получили %v", err)
	}
	if len(repo.data) != 4 {
		t.Fatalf("ожидали 4 фильма, получили %d", len(repo.data))
	}
}

func TestSyncEmptyStand(t *testing.T) {
	repo := newFakeRepo()
	uc := newTestService(fakeProvider{last: 0}, repo, 2)

	if err := uc.SyncMovies(context.Background()); err != nil {
		t.Fatalf("пустой стенд — не ошибка, получили %v", err)
	}
	if len(repo.data) != 0 {
		t.Fatalf("в БД ничего не должно появиться")
	}
}

func TestSyncStandDown(t *testing.T) {
	uc := newTestService(fakeProvider{last: 5, failID: map[int]error{
		(MaxID + 1) / 2: domain.ErrUpstream,
	}}, newFakeRepo(), 2)

	err := uc.SyncMovies(context.Background())
	if !errors.Is(err, domain.ErrUpstream) {
		t.Fatalf("ожидали ErrUpstream, получили %v", err)
	}
}

func TestSyncCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	uc := newTestService(fakeProvider{last: 5}, newFakeRepo(), 2)

	if err := uc.SyncMovies(ctx); err == nil {
		t.Fatal("ожидали ошибку при отменённом контексте")
	}
}

func (r *fakeRepo) GetAllMovies(context.Context) ([]domain.Movie, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	out := make([]domain.Movie, 0, len(r.data))
	for _, m := range r.data {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (r *fakeRepo) GetMoviesByIDs(_ context.Context, ids []int) ([]domain.Movie, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byIDCalls++
	if r.getErr != nil {
		return nil, r.getErr
	}
	var out []domain.Movie
	for _, id := range ids {
		if m, ok := r.data[id]; ok {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func newTestService(p MovieProvider, r MovieRepository, workers int) *Service {
	return NewService(p, r, newFakeIndex(), newFakeCache(), workers)
}
