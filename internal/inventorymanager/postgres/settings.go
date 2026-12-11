package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StoredSetting is the value a person stored for one setting.
type StoredSetting struct {
	Value     string
	UpdatedAt time.Time
}

// Settings returns every stored setting by key.
func (s *Store) Settings(ctx context.Context) (map[string]StoredSetting, error) {
	return readSettings(ctx, s.pool)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readSettings(ctx context.Context, q querier) (map[string]StoredSetting, error) {
	rows, err := q.Query(ctx, `SELECT key, value, updated_at FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]StoredSetting)
	for rows.Next() {
		var (
			key string
			st  StoredSetting
		)
		if err := rows.Scan(&key, &st.Value, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("read settings: %w", err)
		}
		out[key] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	return out, nil
}

// UpdateSettings stores a value for each key of set and removes the stored
// value of each key of remove, in one transaction. Before it commits it
// hands every stored setting, as they would then be, to check; an error
// from check is returned as it is and nothing is stored. It returns the
// stored settings after the change.
func (s *Store) UpdateSettings(ctx context.Context, now time.Time, set map[string]string, remove []string, check func(map[string]StoredSetting) error) (map[string]StoredSetting, error) {
	var out map[string]StoredSetting

	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// One change at a time, so that check sees what will be stored.
		if _, err := tx.Exec(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock settings: %w", err)
		}
		for key, value := range set {
			_, err := tx.Exec(ctx, `
				INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
				WHERE settings.value <> EXCLUDED.value`,
				key, value, now)
			if err != nil {
				return fmt.Errorf("store setting %s: %w", key, err)
			}
		}
		if len(remove) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key = ANY($1)`, remove); err != nil {
				return fmt.Errorf("remove settings: %w", err)
			}
		}

		var err error
		if out, err = readSettings(ctx, tx); err != nil {
			return err
		}
		return check(out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
