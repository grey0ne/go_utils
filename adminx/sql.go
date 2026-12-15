package adminx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/grey0ne/go_utils/db"
)

// The generic SQL over the descriptions of the tables. Identifiers come only from the
// descriptions (quoted); every value is a parameter cast to the column's type.

func qi(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func sqlType(t FieldType) string {
	switch t {
	case Int, FK:
		return "bigint"
	case Float:
		return "double precision"
	case Bool:
		return "boolean"
	case Time:
		return "timestamptz"
	case JSON:
		return "jsonb"
	case UUID:
		return "uuid"
	}
	return "text"
}

func (t *Table) keyType() string {
	if t.KeyUUID {
		return "uuid"
	}
	return "bigint"
}

// columnType is the SQL type of a field's column (an FK: its Ref's key).
func (f Field) columnType() string {
	if f.Type == FK && f.refUUID {
		return "uuid"
	}
	return sqlType(f.Type)
}

// validRef: v is a key of the field's Ref.
func (f Field) validRef(v string) bool {
	if f.refUUID {
		return validUUID(v)
	}
	_, err := strconv.ParseInt(v, 10, 64)
	return err == nil
}

func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			return false
		}
	}
	return true
}

// columns is the select list: the key as text (__key), the link (__link), then every field (json
// and uuid as text, an Expr computed).
func (t *Table) columns() string {
	// Aliased: ORDER BY <column> must mean the table's column, not this text.
	cols := []string{"'' AS __key", "'' AS __link"}
	if t.Key != "" {
		cols[0] = qi(t.Key) + "::text AS __key"
	}
	if t.LinkSQL != "" {
		cols[1] = "(" + t.LinkSQL + ")::text AS __link"
	}
	for _, f := range t.Fields {
		switch {
		case f.Expr != "":
			c := "(" + f.Expr + ")"
			if f.Type == JSON || f.Type == UUID || f.Type == Image || f.Type == Text {
				c += "::text"
			}
			cols = append(cols, c+" AS "+qi("__"+f.Name))
		case f.Type == JSON || f.Type == UUID || f.Type == FK && f.refUUID:
			cols = append(cols, qi(f.Name)+"::text AS "+qi("__"+f.Name))
		default:
			cols = append(cols, qi(f.Name))
		}
	}
	return strings.Join(cols, ", ")
}

// link is the page of a row on the site ("" for none).
func (r Row) link() string {
	s, _ := r.Values["__link"].(string)
	return s
}

func (t *Table) scan(rows pgx.Rows) (Row, error) {
	vals, err := rows.Values()
	if err != nil {
		return Row{}, err
	}
	r := Row{Values: map[string]any{}}
	r.Key, _ = vals[0].(string)
	r.Values["__link"] = vals[1]
	for i, f := range t.Fields {
		r.Values[f.Name] = vals[i+2]
	}
	if t.Key != "" {
		r.Values[t.Key] = r.Key
	}
	return r, nil
}

// query selects the rows of a list.
type query struct {
	Search  string
	Filters map[string]string
	Offset  int
	Limit   int
}

// where builds the conditions of a query (filters by the described columns, the search).
func (t *Table) where(q query) (string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	names := make([]string, 0, len(q.Filters))
	for name := range q.Filters {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		v := q.Filters[name]
		if v == "" {
			continue
		}
		f, ok := t.Field(name)
		if !ok || f.Expr != "" {
			// Not a column of the description (a Related misdescribed): nothing, never everything.
			conds = append(conds, "false")
			continue
		}
		switch {
		case f.Type == FK && f.refUUID:
			if !validUUID(v) {
				conds = append(conds, "false")
				continue
			}
			conds = append(conds, qi(name)+" = "+arg(v)+"::uuid")
		case f.Type == FK || f.Type == Int:
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				conds = append(conds, "false")
				continue
			}
			conds = append(conds, qi(name)+" = "+arg(n))
		case f.Type == Bool:
			conds = append(conds, qi(name)+" = "+arg(v == "true"))
		default:
			conds = append(conds, qi(name)+"::text = "+arg(v))
		}
	}
	if s := strings.TrimSpace(q.Search); s != "" {
		var or []string
		if len(t.Search) > 0 {
			p := arg("%" + likeEscape(s) + "%")
			for _, c := range t.Search {
				or = append(or, qi(c)+"::text ILIKE "+p)
			}
		}
		if t.Key != "" {
			or = append(or, qi(t.Key)+"::text = "+arg(s))
		}
		if len(or) == 0 {
			or = []string{"false"}
		}
		conds = append(conds, "("+strings.Join(or, " OR ")+")")
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

func (t *Table) order() string {
	if t.Order != "" {
		return t.Order
	}
	if t.Key == "" {
		return "1"
	}
	return qi(t.Key) + " DESC"
}

// list returns a page of a table's rows and the number of the rows matching the query.
func (a *Admin) list(ctx context.Context, t *Table, q query) ([]Row, int64, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	q.Offset = max(q.Offset, 0)
	where, args := t.where(q)
	var total int64
	if err := db.QueryRow(ctx, a.DB, "admin.count", `SELECT count(*) FROM `+qi(t.Name)+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	n := len(args)
	args = append(args, q.Limit, q.Offset)
	rows, err := db.Query(ctx, a.DB, "admin.list", `SELECT `+t.columns()+` FROM `+qi(t.Name)+where+
		` ORDER BY `+t.order()+fmt.Sprintf(` LIMIT $%d OFFSET $%d`, n+1, n+2), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := t.scan(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// ErrNotFound: no such row (or table).
var ErrNotFound = db.ErrNotFound

// get returns a row by its key.
func (a *Admin) get(ctx context.Context, t *Table, key string) (Row, error) {
	if t.Key == "" || !validKey(t, key) {
		return Row{}, ErrNotFound
	}
	rows, err := db.Query(ctx, a.DB, "admin.get", `SELECT `+t.columns()+` FROM `+qi(t.Name)+
		` WHERE `+qi(t.Key)+` = $1::text::`+t.keyType(), key)
	if err != nil {
		return Row{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Row{}, err
		}
		return Row{}, ErrNotFound
	}
	return t.scan(rows)
}

func validKey(t *Table, key string) bool {
	if t.KeyUUID {
		return validUUID(key)
	}
	_, err := strconv.ParseInt(key, 10, 64)
	return err == nil
}

// parse reads a form of a table: the values to write (nil: NULL) and the errors per field. On
// creation an empty field with a default is left to the database.
func (t *Table) parse(form url.Values, create bool) (map[string]*string, map[string]string) {
	vals := map[string]*string{}
	errs := map[string]string{}
	for _, f := range t.Fields {
		if !f.writable() {
			continue
		}
		raw := strings.TrimSpace(form.Get(f.Name))
		if f.Type == Bool {
			v := strconv.FormatBool(raw == "on" || raw == "true" || raw == "1")
			vals[f.Name] = &v
			continue
		}
		if raw == "" {
			switch {
			case f.Null:
				vals[f.Name] = nil
			case create && f.Default:
			case f.Type == Text || f.Type == Textarea || f.Type == Image:
				vals[f.Name] = &raw
			default:
				errs[f.Name] = "err.required"
			}
			continue
		}
		v := raw
		switch f.Type {
		case Int, FK:
			if f.Type == FK && f.refUUID {
				if !validUUID(raw) {
					errs[f.Name] = "err.ref"
					continue
				}
			} else if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
				errs[f.Name] = "err.int"
				continue
			}
		case Float:
			v = strings.Replace(raw, ",", ".", 1)
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				errs[f.Name] = "err.number"
				continue
			}
		case Time:
			tm, err := ParseTime(raw)
			if err != nil {
				errs[f.Name] = "err.time"
				continue
			}
			v = tm.Format(time.RFC3339Nano)
		case JSON:
			var x any
			if err := json.Unmarshal([]byte(raw), &x); err != nil {
				errs[f.Name] = "err.json\x00" + err.Error()
				continue
			}
			b, _ := json.Marshal(x)
			v = string(b)
		case Select:
			ok := false
			for _, c := range f.Choices {
				ok = ok || c.Value == raw
			}
			if !ok {
				errs[f.Name] = "err.choice"
				continue
			}
		case Textarea:
			v = form.Get(f.Name) // the text as typed
		}
		vals[f.Name] = &v
	}
	return vals, errs
}

// ParseTime reads a time of a form: the datetime-local value (UTC) or RFC 3339.
func ParseTime(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02 15:04:05",
		"2006-01-02 15:04:05.999999", time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("bad time")
}

// save updates a row (key) or creates one (key ""): the values of parse. It returns the key of
// the row; a refusal of the database is an *Error.
func (a *Admin) save(ctx context.Context, t *Table, key string, vals map[string]*string) (string, error) {
	var cols, exprs []string
	var args []any
	for _, f := range t.Fields {
		v, ok := vals[f.Name]
		if !ok || !f.writable() {
			continue
		}
		args = append(args, v)
		cols = append(cols, qi(f.Name))
		exprs = append(exprs, "$"+strconv.Itoa(len(args))+"::text::"+f.columnType())
	}
	var out string
	var err error
	if key == "" {
		if t.NoCreate || t.Key == "" {
			return "", ErrNotFound
		}
		sql := `INSERT INTO ` + qi(t.Name) + ` DEFAULT VALUES RETURNING ` + qi(t.Key) + `::text`
		if len(cols) > 0 {
			sql = `INSERT INTO ` + qi(t.Name) + ` (` + strings.Join(cols, ", ") + `) VALUES (` + strings.Join(exprs, ", ") +
				`) RETURNING ` + qi(t.Key) + `::text`
		}
		err = db.QueryRow(ctx, a.DB, "admin.insert", sql, args...).Scan(&out)
	} else {
		if !t.Editable() || !validKey(t, key) {
			return "", ErrNotFound
		}
		if len(cols) == 0 {
			return key, nil
		}
		set := make([]string, len(cols))
		for i := range cols {
			set[i] = cols[i] + " = " + exprs[i]
		}
		if t.Updated != "" {
			set = append(set, qi(t.Updated)+" = now()")
		}
		args = append(args, key)
		err = db.QueryRow(ctx, a.DB, "admin.update", `UPDATE `+qi(t.Name)+` SET `+strings.Join(set, ", ")+
			` WHERE `+qi(t.Key)+` = $`+strconv.Itoa(len(args))+`::text::`+t.keyType()+` RETURNING `+qi(t.Key)+`::text`, args...).Scan(&out)
	}
	return out, dbError(db.NotFound(err))
}

// toggle sets a Toggle field of a row.
func (a *Admin) toggle(ctx context.Context, t *Table, key, field string, on bool) error {
	f, ok := t.Field(field)
	if !ok || !f.Toggle || f.Type != Bool || !f.writable() || t.Key == "" || !validKey(t, key) {
		return ErrNotFound
	}
	tag, err := db.Exec(ctx, a.DB, "admin.toggle", `UPDATE `+qi(t.Name)+` SET `+qi(f.Name)+` = $2 WHERE `+qi(t.Key)+` = $1::text::`+t.keyType(), key, on)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return dbError(err)
}

// remove deletes a row (the database cascades to its dependents, as the Django admin did).
func (a *Admin) remove(ctx context.Context, t *Table, key string) error {
	if t.Key == "" || t.NoDelete || !validKey(t, key) {
		return ErrNotFound
	}
	tag, err := db.Exec(ctx, a.DB, "admin.delete", `DELETE FROM `+qi(t.Name)+` WHERE `+qi(t.Key)+` = $1::text::`+t.keyType(), key)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return dbError(err)
}

func dbError(err error) error {
	if err == nil || errors.Is(err, ErrNotFound) {
		return err
	}
	var pe *pgconn.PgError
	detail, constraint := "", ""
	if errors.As(err, &pe) {
		constraint = pe.ConstraintName
		detail = pe.Detail
		if detail == "" {
			detail = pe.ConstraintName
		}
		if detail != "" {
			detail = " (" + detail + ")"
		}
	}
	switch {
	case db.IsUniqueViolation(err):
		return &Error{key: "db.unique", detail: detail, constraint: constraint}
	case db.IsForeignKeyViolation(err):
		return &Error{key: "db.fk", detail: detail, constraint: constraint}
	case db.IsCheckViolation(err):
		return &Error{key: "db.check", detail: detail, constraint: constraint}
	case db.Code(err) == "23502":
		return &Error{key: "db.not_null", detail: detail, constraint: constraint}
	case db.IsDataError(err):
		return &Error{key: "db.data", detail: detail, constraint: constraint}
	}
	return err
}

func (t *Table) titleSQL() string {
	if t.TitleSQL != "" {
		return t.TitleSQL
	}
	return "'#' || " + qi(t.Key)
}

// titles names rows of a table by their keys (the links of foreign keys).
func (a *Admin) titles(ctx context.Context, table string, ids []string) (map[string]string, error) {
	t, ok := a.table(table)
	out := map[string]string{}
	if !ok || t.Key == "" {
		return out, nil
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !validKey(t, id) })
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.Query(ctx, a.DB, "admin.titles", `SELECT `+qi(t.Key)+`::text, (`+t.titleSQL()+`)::text FROM `+qi(t.Name)+
		` WHERE `+qi(t.Key)+` = ANY($1::text[]::`+t.keyType()+`[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var title *string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		if title != nil {
			out[id] = *title
		}
	}
	return out, rows.Err()
}

// option is a row offered by the combobox of a foreign key.
type option struct {
	ID    string
	Title string
}

// options finds rows of a table by a part of their title or by id (the combobox, the filters).
func (a *Admin) options(ctx context.Context, table, q string, limit int) ([]option, error) {
	t, ok := a.table(table)
	if !ok || t.Key == "" {
		return nil, ErrNotFound
	}
	rows, err := db.Query(ctx, a.DB, "admin.options", `SELECT `+qi(t.Key)+`::text, (`+t.titleSQL()+`)::text FROM `+qi(t.Name)+
		` WHERE $1 = '' OR (`+t.titleSQL()+`)::text ILIKE $2 OR `+qi(t.Key)+`::text = $1 ORDER BY `+qi(t.Key)+` DESC LIMIT $3`,
		q, "%"+likeEscape(q)+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []option
	for rows.Next() {
		var o option
		var title *string
		if err := rows.Scan(&o.ID, &title); err != nil {
			return nil, err
		}
		if title != nil {
			o.Title = *title
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// counts returns the number of rows of every table.
func (a *Admin) counts(ctx context.Context) (map[string]int64, error) {
	parts := make([]string, len(a.Tables))
	for i, t := range a.Tables {
		parts[i] = `SELECT ` + strconv.Itoa(i) + `, count(*) FROM ` + qi(t.Name)
	}
	out := map[string]int64{}
	if len(parts) == 0 {
		return out, nil
	}
	rows, err := db.Query(ctx, a.DB, "admin.counts", strings.Join(parts, " UNION ALL "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var n int64
		if err := rows.Scan(&i, &n); err != nil {
			return nil, err
		}
		out[a.Tables[i].Name] = n
	}
	return out, rows.Err()
}
