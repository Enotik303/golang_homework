package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math"

	_ "github.com/jackc/pgx/v5/stdlib" // регистрирует драйвер "pgx" для database/sql
	"github.com/pressly/goose/v3"

	"movieservice/internal/domain"
)

type Repository struct {
	db *sql.DB
}

func NewRepository(ctx context.Context, dsn string) (*Repository, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("открытие соединения с postgres: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("проверка соединения с postgres: %w", err)
	}
	return &Repository{db: db}, nil
}

func (r *Repository) Close() error {
	return r.db.Close()
}

func (r *Repository) Migrate(migrationsFS fs.FS) error {
	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("установка диалекта goose: %w", err)
	}
	if err := goose.Up(r.db, "."); err != nil {
		return fmt.Errorf("применение миграций: %w", err)
	}
	return nil
}

func (r *Repository) SaveMovies(ctx context.Context, movies []domain.Movie) error {
	if len(movies) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("начало транзакции: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO movies (id, title, year, director)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO NOTHING
	`)
	if err != nil {
		return fmt.Errorf("подготовка запроса вставки: %w", err)
	}
	defer stmt.Close()

	for _, m := range movies {
		if _, err := stmt.ExecContext(ctx, m.ID, m.Title, m.Year, m.Director); err != nil {
			return fmt.Errorf("сохранение фильма %d: %w", m.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("фиксация транзакции: %w", err)
	}
	return nil
}

func (r *Repository) GetExistingIDs(ctx context.Context) (map[int]struct{}, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM movies`)
	if err != nil {
		return nil, fmt.Errorf("чтение списка id из БД: %w", err)
	}
	defer rows.Close()

	existing := make(map[int]struct{})
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("сканирование id: %w", err)
		}
		existing[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("итерация по id: %w", err)
	}
	return existing, nil
}

func (r *Repository) GetMoviesByRange(ctx context.Context, from, to int) ([]domain.Movie, error) {
	if from > math.MaxInt32 {
		return nil, nil
	}
	to = min(to, math.MaxInt32)

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, title, year, director
		FROM movies
		WHERE id >= $1 AND id <= $2
		ORDER BY id ASC
	`, from, to)
	if err != nil {
		return nil, fmt.Errorf("чтение фильмов [%d..%d] из БД: %w", from, to, err)
	}
	defer rows.Close()

	var movies []domain.Movie
	for rows.Next() {
		var m domain.Movie
		if err := rows.Scan(&m.ID, &m.Title, &m.Year, &m.Director); err != nil {
			return nil, fmt.Errorf("сканирование фильма: %w", err)
		}
		movies = append(movies, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("итерация по фильмам: %w", err)
	}
	return movies, nil
}

func (r *Repository) GetLastMovie(ctx context.Context) (domain.Movie, error) {
	var m domain.Movie
	err := r.db.QueryRowContext(ctx, `
		SELECT id, title, year, director
		FROM movies
		ORDER BY id DESC
		LIMIT 1
	`).Scan(&m.ID, &m.Title, &m.Year, &m.Director)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Movie{}, fmt.Errorf("в БД нет ни одного фильма: %w", domain.ErrNotFound)
	}
	if err != nil {
		return domain.Movie{}, fmt.Errorf("чтение последнего фильма из БД: %w", err)
	}
	return m, nil
}
