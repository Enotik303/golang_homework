package searchstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"movieservice/internal/domain"
)

const (
	indexPrefix = "search:index:"
	cachePrefix = "search:cache:"

	pipelineBatch = 500
	membersBatch  = 1000
	scanCount     = 1000
)

type Store struct {
	client *redis.Client
}

func New(ctx context.Context, addr string) (*Store, error) {
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("проверка соединения с redis (%s): %w", addr, err)
	}
	return &Store{client: client}, nil
}

func (s *Store) Close() error {
	return s.client.Close()
}


func (s *Store) ReplaceIndex(ctx context.Context, index map[string][]int) error {
	if err := s.deleteByPrefix(ctx, indexPrefix); err != nil {
		return fmt.Errorf("очистка старого индекса: %w", err)
	}

	words := make([]string, 0, len(index))
	for w := range index {
		words = append(words, w)
	}
	sort.Strings(words)

	pipe := s.client.Pipeline()
	queued := 0
	flush := func() error {
		if queued == 0 {
			return nil
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		pipe = s.client.Pipeline()
		queued = 0
		return nil
	}

	for _, w := range words {
		ids := index[w]
		for start := 0; start < len(ids); start += membersBatch {
			chunk := ids[start:min(start+membersBatch, len(ids))]
			members := make([]any, len(chunk))
			for i, id := range chunk {
				members[i] = id
			}
			pipe.SAdd(ctx, indexPrefix+w, members...)
			queued++
			if queued >= pipelineBatch {
				if err := flush(); err != nil {
					return fmt.Errorf("запись индекса: %w", err)
				}
			}
		}
	}
	if err := flush(); err != nil {
		return fmt.Errorf("запись индекса: %w", err)
	}
	return nil
}

func (s *Store) IDsByWords(ctx context.Context, words []string) ([][]int, error) {
	if len(words) == 0 {
		return nil, nil
	}

	pipe := s.client.Pipeline()
	cmds := make([]*redis.StringSliceCmd, len(words))
	for i, w := range words {
		cmds[i] = pipe.SMembers(ctx, indexPrefix+w)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("чтение индекса из redis: %w", err)
	}

	out := make([][]int, len(words))
	for i, cmd := range cmds {
		members, err := cmd.Result()
		if err != nil {
			return nil, fmt.Errorf("чтение индекса из redis: %w", err)
		}
		ids := make([]int, 0, len(members))
		for _, m := range members {
			id, err := strconv.Atoi(m)
			if err != nil {
				return nil, fmt.Errorf("некорректный id %q в индексе: %w", m, err)
			}
			ids = append(ids, id)
		}
		out[i] = ids
	}
	return out, nil
}


func (s *Store) GetCache(ctx context.Context, key string) ([]domain.Movie, bool, error) {
	data, err := s.client.Get(ctx, cachePrefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("чтение кэша из redis: %w", err)
	}

	movies := []domain.Movie{}
	if err := json.Unmarshal(data, &movies); err != nil {
		return nil, false, fmt.Errorf("разбор кэша: %w", err)
	}
	return movies, true, nil
}

func (s *Store) SetCache(ctx context.Context, key string, movies []domain.Movie, ttl time.Duration) error {
	data, err := json.Marshal(movies)
	if err != nil {
		return fmt.Errorf("сериализация кэша: %w", err)
	}
	if err := s.client.Set(ctx, cachePrefix+key, data, ttl).Err(); err != nil {
		return fmt.Errorf("запись кэша в redis: %w", err)
	}
	return nil
}

func (s *Store) FlushCache(ctx context.Context) error {
	return s.deleteByPrefix(ctx, cachePrefix)
}

func (s *Store) deleteByPrefix(ctx context.Context, prefix string) error {
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, prefix+"*", scanCount).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := s.client.Unlink(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}
