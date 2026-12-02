package execution

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultPageLimit = 25
const maxPageLimit = 100

type listPage struct {
	limit int
	at    string
	id    string
}

type pageOrder struct {
	timeColumn string
	idColumn   string
	newest     bool
}

type itemList[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
	TotalCount *int   `json:"total_count,omitempty"`
}

func selectCountedListPage[T any](ctx context.Context, db *sql.DB, columns, filter string, args []any,
	order pageOrder, page listPage, scan func(scanner) (T, error), key func(T) (string, string),
) (itemList[T], error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return itemList[T]{}, err
	}
	defer tx.Rollback()
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*)"+filter, args...).Scan(&total); err != nil {
		return itemList[T]{}, err
	}
	result, err := selectListPage(ctx, tx, "SELECT "+columns+filter, args, order, page, scan, key)
	if err != nil {
		return result, err
	}
	result.TotalCount = &total
	return result, tx.Commit()
}

func readListPage(values url.Values) (listPage, error) {
	page := listPage{limit: defaultPageLimit}
	if value := values.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > maxPageLimit {
			return page, invalid("limit must be between 1 and 100")
		}
		page.limit = limit
	}
	value := values.Get("cursor")
	if value == "" {
		return page, nil
	}
	if len(value) > 256 {
		return page, invalid("invalid cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return page, invalid("invalid cursor")
	}
	at, id, found := strings.Cut(string(decoded), "\x00")
	if !found || id == "" || strings.ContainsRune(id, 0) {
		return page, invalid("invalid cursor")
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		return page, invalid("invalid cursor")
	}
	page.at, page.id = at, id
	return page, nil
}

func selectListPage[T any](ctx context.Context, db queryer, query string, args []any,
	order pageOrder, page listPage, scan func(scanner) (T, error), key func(T) (string, string),
) (itemList[T], error) {
	operator, direction := ">", "ASC"
	if order.newest {
		operator, direction = "<", "DESC"
	}
	if page.at != "" {
		query += fmt.Sprintf(" AND (%s %s ? OR (%s = ? AND %s > ?))", order.timeColumn, operator, order.timeColumn, order.idColumn)
		args = append(args, page.at, page.at, page.id)
	}
	query += fmt.Sprintf(" ORDER BY %s %s, %s ASC LIMIT ?", order.timeColumn, direction, order.idColumn)
	args = append(args, page.limit+1)
	items, err := scanList(ctx, db, query, scan, args...)
	if err != nil {
		return itemList[T]{}, err
	}
	result := itemList[T]{Items: items}
	if len(items) > page.limit {
		result.Items = items[:page.limit]
		at, id := key(result.Items[page.limit-1])
		result.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(at + "\x00" + id))
	}
	return result, nil
}

func sendListPage[T any](w http.ResponseWriter, r *http.Request, db *sql.DB, query string, args []any,
	order pageOrder, scan func(scanner) (T, error), key func(T) (string, string),
) {
	page, err := readListPage(r.URL.Query())
	if err != nil {
		reply[any](w, 0, nil, err)
		return
	}
	result, err := selectListPage(r.Context(), db, query, args, order, page, scan, key)
	reply(w, http.StatusOK, result, err)
}

type listFilter struct{ name, column string }

// Column and table names are declared by routing code. Query values are SQL parameters.
func addListFilters(base string, args []any, values url.Values, filters ...listFilter) (string, []any) {
	for _, filter := range filters {
		if value := values.Get(filter.name); value != "" {
			base += " AND " + filter.column + "=?"
			args = append(args, value)
		}
	}
	return base, args
}

var pendingOrder = pageOrder{timeColumn: "p.created_at", idColumn: "p.id"}

func pendingKey(p Pending) (string, string) { return p.CreatedAt, p.ID }
