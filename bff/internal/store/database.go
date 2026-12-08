package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// Database preserves the database/sql API while adapting bound parameters to
// PostgreSQL. SQL values must always be passed as arguments, never interpolated.
type Database struct {
	*sql.DB
	driver string
}

func (d *Database) bind(query string) string {
	if d.driver != "postgres" {
		return query
	}
	var out strings.Builder
	arg := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '\'' || c == '"':
			quote := c
			out.WriteByte(c)
			for i++; i < len(query); i++ {
				out.WriteByte(query[i])
				if query[i] == quote {
					if i+1 < len(query) && query[i+1] == quote {
						i++
						out.WriteByte(query[i])
						continue
					}
					break
				}
			}
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			for ; i < len(query) && query[i] != '\n'; i++ {
				out.WriteByte(query[i])
			}
			if i < len(query) {
				out.WriteByte('\n')
			}
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				out.WriteString(query[i:])
				return out.String()
			}
			end += i + 4
			out.WriteString(query[i:end])
			i = end - 1
		case c == '?':
			arg++
			out.WriteByte('$')
			out.WriteString(strconv.Itoa(arg))
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func (d *Database) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return d.DB.ExecContext(ctx, d.bind(q), args...)
}
func (d *Database) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, d.bind(q), args...)
}
func (d *Database) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, d.bind(q), args...)
}
func (d *Database) Exec(q string, args ...any) (sql.Result, error) {
	return d.ExecContext(context.Background(), q, args...)
}
func (d *Database) Query(q string, args ...any) (*sql.Rows, error) {
	return d.QueryContext(context.Background(), q, args...)
}
func (d *Database) QueryRow(q string, args ...any) *sql.Row {
	return d.QueryRowContext(context.Background(), q, args...)
}

type Transaction struct {
	*sql.Tx
	db *Database
}

func (d *Database) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Transaction, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Transaction{Tx: tx, db: d}, nil
}
func (t *Transaction) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, t.db.bind(q), args...)
}
func (t *Transaction) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.Tx.QueryContext(ctx, t.db.bind(q), args...)
}
func (t *Transaction) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return t.Tx.QueryRowContext(ctx, t.db.bind(q), args...)
}

// sqliteTableColumns closes the metadata query before callers alter the table.
func (d *Database) sqliteTableColumns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := d.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}
