package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"movieservice/internal/domain"
)

const (
	MaxID    = 99999
	MaxRange = 10000

	syncBatchSize = 500

	maxRateLimitRetries = 5
	defaultRetryDelay   = 100 * time.Millisecond
)

type MovieProvider interface {
	GetMovie(ctx context.Context, id int) (domain.Movie, error)
}


type MovieRepository interface {
	SaveMovies(ctx context.Context, movies []domain.Movie) error
	GetExistingIDs(ctx context.Context) (map[int]struct{}, error)
	GetMoviesByRange(ctx context.Context, from, to int) ([]domain.Movie, error)
	GetLastMovie(ctx context.Context) (domain.Movie, error)
	GetAllMovies(ctx context.Context) ([]domain.Movie, error)
	GetMoviesByIDs(ctx context.Context, ids []int) ([]domain.Movie, error)
}

type MovieUseCase interface {
	LoadMovies(ctx context.Context, from, to int) ([]domain.Movie, error)
	GetLastMovie(ctx context.Context) (domain.Movie, error)
	Search(ctx context.Context, q string) ([]domain.Movie, error)
}

type MovieSyncer interface {
	SyncMovies(ctx context.Context) error
}

type Service struct {
	provider   MovieProvider
	repo       MovieRepository
	index      SearchIndex
	cache      SearchCache
	workers    int
	retryDelay time.Duration
}

var (
	_ MovieUseCase  = (*Service)(nil)
	_ MovieSyncer   = (*Service)(nil)
	_ SearchIndexer = (*Service)(nil)
)

func NewService(provider MovieProvider, repo MovieRepository, index SearchIndex, cache SearchCache, workers int) *Service {
	if workers <= 0 {
		workers = 1
	}
	return &Service{
		provider:   provider,
		repo:       repo,
		index:      index,
		cache:      cache,
		workers:    workers,
		retryDelay: defaultRetryDelay,
	}
}

func (s *Service) LoadMovies(ctx context.Context, from, to int) ([]domain.Movie, error) {
	if from < 1 || to < from || to-from+1 > MaxRange {
		return nil, fmt.Errorf("%w: from=%d, to=%d (нужно 1 <= from <= to, не более %d фильмов)",
			domain.ErrInvalidRange, from, to, MaxRange)
	}

	movies, err := s.repo.GetMoviesByRange(ctx, from, to)
	if err != nil {
		return nil, err
	}

	total := to - from + 1
	if len(movies) == total {
		return movies, nil
	}

	found := make(map[int]struct{}, len(movies))
	for _, m := range movies {
		found[m.ID] = struct{}{}
	}
	var failures []domain.LoadFailure
	for offset := 0; offset < total; offset++ {
		id := from + offset
		if _, ok := found[id]; !ok {
			failures = append(failures, domain.LoadFailure{
				ID:  id,
				Err: fmt.Errorf("фильм %d: %w", id, domain.ErrNotFound),
			})
		}
	}

	if len(movies) == 0 {
		return nil, failures[0].Err
	}
	return movies, &domain.PartialLoadError{Failures: failures}
}

func (s *Service) GetLastMovie(ctx context.Context) (domain.Movie, error) {
	return s.repo.GetLastMovie(ctx)
}

func (s *Service) SyncMovies(ctx context.Context) error {
	lastID, err := s.findLastOnStand(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		slog.Info("на стенде нет фильмов, синхронизировать нечего")
		return nil
	}
	if err != nil {
		return fmt.Errorf("поиск последнего фильма на стенде: %w", err)
	}

	existing, err := s.repo.GetExistingIDs(ctx)
	if err != nil {
		return err
	}

	missing := make([]int, 0, lastID)
	for id := 1; id <= lastID; id++ {
		if _, ok := existing[id]; !ok {
			missing = append(missing, id)
		}
	}
	slog.Info("синхронизация с фильм-стендом", "last_id", lastID, "в_бд", len(existing), "не_хватает", len(missing))

	var (
		failures []domain.LoadFailure
		saved    int
	)
	for start := 0; start < len(missing); start += syncBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := missing[start:min(start+syncBatchSize, len(missing))]

		movies, failed := s.fetchMovies(ctx, batch)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.repo.SaveMovies(ctx, movies); err != nil {
			return err
		}
		saved += len(movies)

		for _, f := range failed {
			if !errors.Is(f.Err, domain.ErrNotFound) {
				failures = append(failures, f)
			}
		}
	}
	slog.Info("синхронизация завершена", "сохранено", saved, "ошибок", len(failures))

	if len(failures) > 0 {
		return fmt.Errorf("синхронизация завершена не полностью: %w", &domain.PartialLoadError{Failures: failures})
	}
	return nil
}

func (s *Service) findLastOnStand(ctx context.Context) (int, error) {
	lo, hi := 0, MaxID
	for lo < hi {
		mid := (lo + hi + 1) / 2
		_, err := s.getWithRetry(ctx, mid)
		switch {
		case err == nil:
			lo = mid
		case errors.Is(err, domain.ErrNotFound):
			hi = mid - 1
		default:
			return 0, err
		}
	}
	if lo == 0 {
		return 0, fmt.Errorf("на стенде нет ни одного фильма: %w", domain.ErrNotFound)
	}
	return lo, nil
}

type result struct {
	id    int
	movie domain.Movie
	err   error
}

func (s *Service) fetchMovies(ctx context.Context, ids []int) ([]domain.Movie, []domain.LoadFailure) {
	if len(ids) == 0 {
		return nil, nil
	}

	jobs := make(chan int, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)

	results := make(chan result, len(ids))

	var wg sync.WaitGroup
	for w := 0; w < min(s.workers, len(ids)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if ctx.Err() != nil {
					return
				}
				m, err := s.getWithRetry(ctx, id)
				results <- result{id: id, movie: m, err: err}
			}
		}()
	}
	wg.Wait()
	close(results)

	all := make([]result, 0, len(ids))
	for r := range results {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })

	movies := make([]domain.Movie, 0, len(all))
	var failures []domain.LoadFailure
	for _, r := range all {
		if r.err != nil {
			failures = append(failures, domain.LoadFailure{ID: r.id, Err: r.err})
			continue
		}
		movies = append(movies, r.movie)
	}
	return movies, failures
}

func (s *Service) getWithRetry(ctx context.Context, id int) (domain.Movie, error) {
	var (
		m   domain.Movie
		err error
	)
	for attempt := 0; attempt <= maxRateLimitRetries; attempt++ {
		m, err = s.provider.GetMovie(ctx, id)
		if !errors.Is(err, domain.ErrRateLimited) {
			return m, err
		}
		select {
		case <-ctx.Done():
			return domain.Movie{}, ctx.Err()
		case <-time.After(s.retryDelay * time.Duration(attempt+1)):
		}
	}
	return m, err
}
