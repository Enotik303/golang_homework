package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"movieservice/internal/domain"
)

const SearchCacheTTL = 3600 * time.Second

type SearchIndex interface {
	ReplaceIndex(ctx context.Context, index map[string][]int) error
	IDsByWords(ctx context.Context, words []string) ([][]int, error)
}

type SearchCache interface {
	GetCache(ctx context.Context, key string) (movies []domain.Movie, found bool, err error)
	SetCache(ctx context.Context, key string, movies []domain.Movie, ttl time.Duration) error
	FlushCache(ctx context.Context) error
}

type SearchIndexer interface {
	RebuildSearchIndex(ctx context.Context) error
}

func (s *Service) RebuildSearchIndex(ctx context.Context) error {
	movies, err := s.repo.GetAllMovies(ctx)
	if err != nil {
		return err
	}

	index := make(map[string][]int)
	for _, m := range movies {
		for _, w := range uniqueTokens(m.Title + " " + m.Director) {
			index[w] = append(index[w], m.ID)
		}
	}

	if err := s.index.ReplaceIndex(ctx, index); err != nil {
		return fmt.Errorf("построение индекса: %w", err)
	}
	if err := s.cache.FlushCache(ctx); err != nil {
		return fmt.Errorf("сброс кэша поиска: %w", err)
	}
	slog.Info("поисковый индекс построен", "фильмов", len(movies), "слов", len(index))
	return nil
}

func (s *Service) Search(ctx context.Context, q string) ([]domain.Movie, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, fmt.Errorf("%w: параметр q обязателен и не должен быть пустым", domain.ErrInvalidQuery)
	}

	words := uniqueTokens(q)
	if len(words) == 0 {
		return []domain.Movie{}, nil
	}

	key := cacheKey(words)
	cached, found, err := s.cache.GetCache(ctx, key)
	if err != nil {
		slog.Warn("не удалось прочитать кэш поиска", "err", err)
	} else if found {
		return cached, nil
	}

	lists, err := s.index.IDsByWords(ctx, words)
	if err != nil {
		return nil, fmt.Errorf("поиск по индексу: %w", err)
	}

	movies := []domain.Movie{}
	if ids := intersect(lists); len(ids) > 0 {
		fromDB, err := s.repo.GetMoviesByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		if fromDB != nil {
			movies = fromDB
		}
	}

	if err := s.cache.SetCache(ctx, key, movies, SearchCacheTTL); err != nil {
		slog.Warn("не удалось записать кэш поиска", "err", err)
	}
	return movies, nil
}

func cacheKey(words []string) string {
	sorted := append([]string(nil), words...)
	sort.Strings(sorted)
	return strings.Join(sorted, " ")
}

func intersect(lists [][]int) []int {
	if len(lists) == 0 {
		return nil
	}
	set := make(map[int]struct{}, len(lists[0]))
	for _, id := range lists[0] {
		set[id] = struct{}{}
	}
	for _, l := range lists[1:] {
		next := make(map[int]struct{}, len(set))
		for _, id := range l {
			if _, ok := set[id]; ok {
				next[id] = struct{}{}
			}
		}
		set = next
		if len(set) == 0 {
			return nil
		}
	}
	ids := make([]int, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}
