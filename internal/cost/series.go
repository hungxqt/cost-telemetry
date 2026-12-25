package cost

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
)

// SeriesRow is one row of semantic.SeriesSQL.
type SeriesRow struct {
	Period   time.Time
	Value    string
	Currency string
	Amount   money.Decimal
}

// ReadSeries runs a compiled semantic.SeriesSQL query in a tenant transaction.
func ReadSeries(ctx context.Context, tx pgx.Tx, c semantic.Compiled) ([]SeriesRow, error) {
	rows, err := tx.Query(ctx, c.SQL, c.Args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SeriesRow
	for rows.Next() {
		var r SeriesRow
		if err := rows.Scan(&r.Period, &r.Value, &r.Currency, &r.Amount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
