package quarry

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
)

const (
	cookieName = "seha_quarry"
	pageSize   = 50
	sqlRows    = 500
	timeout    = 15 * time.Second
)

// Server serves the console to one browser of the local machine.
type Server struct {
	DB       *data.DB
	Database string // name shown in the header
	Log      io.Writer

	mu      sync.Mutex
	link    string // one-time token of the printed URL; empty once used
	session string
	csrf    string
	hosts   map[string]bool
	origin  string
	pages   map[string]*template.Template
}

func random() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("seha: random source unavailable")
	}
	return hex.EncodeToString(b)
}

func same(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Listen binds a loopback port (0 picks one) and returns the URL to open.
func (s *Server) Listen(port int) (net.Listener, string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, "", err
	}
	p := ln.Addr().(*net.TCPAddr).Port
	s.link, s.session, s.csrf = random(), random(), random()
	s.origin = fmt.Sprintf("http://127.0.0.1:%d", p)
	s.hosts = map[string]bool{fmt.Sprintf("127.0.0.1:%d", p): true, fmt.Sprintf("localhost:%d", p): true}
	if s.pages == nil {
		s.pages = parsePages()
	}
	return ln, s.origin + "/?k=" + s.link, nil
}

// Serve runs until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Handler applies the access checks around every page.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /quarry.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		io.WriteString(w, css)
	})
	mux.HandleFunc("GET /t/{table}", s.browse)
	mux.HandleFunc("GET /t/{table}/structure", s.structure)
	mux.HandleFunc("GET /t/{table}/edit", s.editForm)
	mux.HandleFunc("POST /t/{table}/edit", s.save)
	mux.HandleFunc("GET /t/{table}/delete", s.deleteForm)
	mux.HandleFunc("POST /t/{table}/delete", s.delete)
	mux.HandleFunc("GET /sql", s.sqlForm)
	mux.HandleFunc("POST /sql", s.sqlRun)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if !s.hosts[r.Host] {
			http.Error(w, i18n.T("Host refused."), http.StatusForbidden)
			return
		}
		if k := r.URL.Query().Get("k"); k != "" && r.URL.Path == "/" && r.Method == http.MethodGet {
			s.mu.Lock()
			ok := same(k, s.link)
			if ok {
				s.link = ""
			}
			s.mu.Unlock()
			if !ok {
				http.Error(w, i18n.T("This link was already used. Restart lode quarry for a new one."), http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.session, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		ck, err := r.Cookie(cookieName)
		if err != nil || !same(ck.Value, s.session) {
			http.Error(w, i18n.T("Open the link printed by lode quarry."), http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o != "" && o != s.origin {
				http.Error(w, i18n.T("Origin refused."), http.StatusForbidden)
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				http.Error(w, i18n.T("Origin refused."), http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
			if !same(r.PostFormValue("_csrf"), s.csrf) {
				http.Error(w, i18n.T("Form expired. Reload the page."), http.StatusForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// ── Pages ───────────────────────────────────────────────────────────────

type view struct {
	Title    string
	Database string
	Engine   string
	CSRF     string
	Tables   []*Table
	Current  string
	Error    string
	Notice   string
	Body     any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, v view) {
	v.Database, v.Engine, v.CSRF = s.Database, s.DB.Dialect().Name(), s.csrf
	if v.Tables == nil {
		s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
			names, err := tables(ctx, conn, s.DB.Dialect())
			for _, n := range names {
				v.Tables = append(v.Tables, &Table{Name: n})
			}
			return err
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if v.Error != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	if err := s.pages[name].ExecuteTemplate(w, "layout", v); err != nil {
		fmt.Fprintln(s.Log, "quarry:", err)
	}
}

func (s *Server) withConn(r *http.Request, fn func(context.Context, *sql.Conn) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(ctx, conn)
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	var list []*Table
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		names, err := tables(ctx, conn, s.DB.Dialect())
		if err != nil {
			return err
		}
		for _, n := range names {
			t, err := describe(ctx, conn, s.DB.Dialect(), n)
			if err != nil {
				return err
			}
			list = append(list, t)
		}
		return nil
	})
	v := view{Title: i18n.T("Tables"), Tables: list, Body: list}
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, r, "home", v)
}

// table loads the table named in the path, or answers 404.
func (s *Server) table(w http.ResponseWriter, r *http.Request, ctx context.Context, conn *sql.Conn) (*Table, bool) {
	name := r.PathValue("table")
	names, err := tables(ctx, conn, s.DB.Dialect())
	if err == nil {
		for _, n := range names {
			if n == name {
				t, err := describe(ctx, conn, s.DB.Dialect(), n)
				if err == nil {
					return t, true
				}
			}
		}
	}
	http.Error(w, i18n.T("Unknown table."), http.StatusNotFound)
	return nil, false
}

type browseBody struct {
	T            *Table
	Cols         []Column
	Rows         [][]Cell
	Keys         []string
	Page, Pages  int
	Sort, Dir    string
	FilterCol, Q string
	Prev, Next   string
	Matched      int64
}

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	var v view
	var b browseBody
	found := true
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		t, ok := s.table(w, r, ctx, conn)
		if !ok {
			found = false
			return nil
		}
		d := s.DB.Dialect()
		q := r.URL.Query()
		b.T, b.Page, b.Dir = t, 1, "asc"
		if p, err := strconv.Atoi(q.Get("page")); err == nil && p > 1 && p < 1_000_000 {
			b.Page = p
		}
		if q.Get("dir") == "desc" {
			b.Dir = "desc"
		}
		if c, ok := t.Col(q.Get("sort")); ok && !c.Secret {
			b.Sort = c.Name
		}
		var sel []string
		for _, c := range t.Columns {
			if !c.Secret {
				sel = append(sel, d.Quote(c.Name))
				b.Cols = append(b.Cols, c)
			}
		}
		pk := t.PK()
		where, args := "", []any{}
		if c, ok := t.Col(q.Get("col")); ok && !c.Secret && q.Get("q") != "" {
			b.FilterCol, b.Q = c.Name, q.Get("q")
			esc := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(b.Q)
			where = " WHERE " + textCast(d, c.Name) + " LIKE " + d.Placeholder(1) + " ESCAPE '!'"
			args = append(args, "%"+esc+"%")
		}
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+d.Quote(t.Name)+where, args...).Scan(&b.Matched); err != nil {
			return err
		}
		b.Pages = max(1, int((b.Matched+pageSize-1)/pageSize))
		order := ""
		switch {
		case b.Sort != "":
			order = " ORDER BY " + d.Quote(b.Sort) + " " + strings.ToUpper(b.Dir)
			if pk != "" && pk != b.Sort {
				order += ", " + d.Quote(pk)
			}
		case pk != "":
			order = " ORDER BY " + d.Quote(pk)
		}
		keyAt := -1
		for i, c := range b.Cols {
			if c.Name == pk {
				keyAt = i
			}
		}
		if len(sel) == 0 {
			return nil
		}
		rows, err := conn.QueryContext(ctx, "SELECT "+strings.Join(sel, ", ")+" FROM "+d.Quote(t.Name)+where+order+
			fmt.Sprintf(" LIMIT %d OFFSET %d", pageSize, (b.Page-1)*pageSize), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		_, b.Rows, _, err = scanAll(rows, pageSize, 80)
		if keyAt >= 0 {
			for _, row := range b.Rows {
				b.Keys = append(b.Keys, row[keyAt].Text)
			}
		}
		link := func(page int) string {
			u := url.Values{"page": {strconv.Itoa(page)}}
			if b.Sort != "" {
				u.Set("sort", b.Sort)
				u.Set("dir", b.Dir)
			}
			if b.Q != "" {
				u.Set("col", b.FilterCol)
				u.Set("q", b.Q)
			}
			return "?" + u.Encode()
		}
		if b.Page > 1 {
			b.Prev = link(b.Page - 1)
		}
		if b.Page < b.Pages {
			b.Next = link(b.Page + 1)
		}
		return err
	})
	if !found {
		return
	}
	v.Title, v.Current, v.Body = r.PathValue("table"), r.PathValue("table"), b
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, r, "browse", v)
}

func (s *Server) structure(w http.ResponseWriter, r *http.Request) {
	var t *Table
	found := true
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		var ok bool
		t, ok = s.table(w, r, ctx, conn)
		found = ok
		return nil
	})
	if !found {
		return
	}
	v := view{Title: t.Name, Current: t.Name, Body: t}
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, r, "structure", v)
}

// ── Rows ────────────────────────────────────────────────────────────────

type field struct {
	Column
	Value string
	Null  bool
}

type editBody struct {
	T      *Table
	Key    string
	Fields []field
	New    bool
}

func (s *Server) loadRow(ctx context.Context, conn *sql.Conn, t *Table, key string) ([]field, error) {
	d := s.DB.Dialect()
	var sel []string
	var cols []Column
	for _, c := range t.Columns {
		if !c.Secret {
			sel = append(sel, d.Quote(c.Name))
			cols = append(cols, c)
		}
	}
	rows, err := conn.QueryContext(ctx, "SELECT "+strings.Join(sel, ", ")+" FROM "+d.Quote(t.Name)+" WHERE "+keyExpr(d, t.PK(), 1), key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	_, got, _, err := scanAll(rows, 2, 0)
	if err != nil {
		return nil, err
	}
	if len(got) != 1 {
		return nil, errors.New(i18n.T("Row not found."))
	}
	out := make([]field, len(cols))
	for i, c := range cols {
		out[i] = field{Column: c, Value: got[0][i].Text, Null: got[0][i].Null}
	}
	return out, nil
}

func (s *Server) editable(w http.ResponseWriter, t *Table) bool {
	switch {
	case t.ReadOnly:
		http.Error(w, i18n.T("SEHA tables are read-only here."), http.StatusForbidden)
	case t.PK() == "":
		http.Error(w, i18n.T("Editing needs a single-column primary key."), http.StatusForbidden)
	default:
		return true
	}
	return false
}

func (s *Server) editForm(w http.ResponseWriter, r *http.Request) {
	var b editBody
	found, err := true, error(nil)
	err = s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		t, ok := s.table(w, r, ctx, conn)
		if !ok || !s.editable(w, t) {
			found = false
			return nil
		}
		b.T, b.Key = t, r.URL.Query().Get("pk")
		if b.Key == "" {
			b.New = true
			for _, c := range t.Columns {
				if !c.Secret {
					b.Fields = append(b.Fields, field{Column: c})
				}
			}
			return nil
		}
		var err error
		b.Fields, err = s.loadRow(ctx, conn, t, b.Key)
		return err
	})
	if !found {
		return
	}
	v := view{Title: r.PathValue("table"), Current: r.PathValue("table"), Body: b}
	if r.URL.Query().Get("saved") == "1" {
		v.Notice = i18n.T("Saved.")
	}
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, r, "edit", v)
}

func (s *Server) save(w http.ResponseWriter, r *http.Request) {
	var b editBody
	var target string
	found := true
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		t, ok := s.table(w, r, ctx, conn)
		if !ok || !s.editable(w, t) {
			found = false
			return nil
		}
		d := s.DB.Dialect()
		b.T, b.Key, b.New = t, r.PostFormValue("pk"), r.PostFormValue("pk") == ""
		pk := t.PK()
		var cols, vals []string
		var args []any
		for _, c := range t.Columns {
			if c.Secret {
				continue
			}
			f := field{Column: c, Value: r.PostFormValue("v_" + c.Name), Null: r.PostFormValue("null_"+c.Name) == "1"}
			b.Fields = append(b.Fields, f)
			if b.New {
				if !f.Null && f.Value == "" {
					continue
				}
			} else {
				if c.Name == pk {
					continue
				}
				wasNull := r.PostFormValue("onull_"+c.Name) == "1"
				if f.Null == wasNull && (f.Null || f.Value == r.PostFormValue("o_"+c.Name)) {
					continue
				}
			}
			p, err := param(d, c, len(args)+1)
			if err != nil {
				return err
			}
			cols, vals = append(cols, d.Quote(c.Name)), append(vals, p)
			if f.Null {
				args = append(args, nil)
			} else {
				args = append(args, f.Value)
			}
		}
		if b.New {
			if len(cols) == 0 {
				return errors.New(i18n.T("Fill at least one field."))
			}
			if _, err := conn.ExecContext(ctx, "INSERT INTO "+d.Quote(t.Name)+" ("+strings.Join(cols, ", ")+") VALUES ("+strings.Join(vals, ", ")+")", args...); err != nil {
				return err
			}
			i18n.Fprintf(s.Log, "quarry: row added to %s\n", t.Name)
			if key := r.PostFormValue("v_" + pk); key != "" {
				target = "/t/" + t.Name + "/edit?" + url.Values{"pk": {key}, "saved": {"1"}}.Encode()
			} else {
				target = "/t/" + t.Name
			}
			return nil
		}
		target = "/t/" + t.Name + "/edit?" + url.Values{"pk": {b.Key}, "saved": {"1"}}.Encode()
		if len(cols) == 0 {
			return nil
		}
		sets := make([]string, len(cols))
		for i := range cols {
			sets[i] = cols[i] + " = " + vals[i]
		}
		args = append(args, b.Key)
		res, err := conn.ExecContext(ctx, "UPDATE "+d.Quote(t.Name)+" SET "+strings.Join(sets, ", ")+" WHERE "+keyExpr(d, pk, len(args)), args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 1 {
			return errors.New("more than one row updated")
		}
		i18n.Fprintf(s.Log, "quarry: row %s updated in %s\n", b.Key, t.Name)
		return nil
	})
	if !found {
		return
	}
	if err != nil {
		s.render(w, r, "edit", view{Title: r.PathValue("table"), Current: r.PathValue("table"), Body: b, Error: err.Error()})
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) deleteForm(w http.ResponseWriter, r *http.Request) {
	var b editBody
	found := true
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		t, ok := s.table(w, r, ctx, conn)
		if !ok || !s.editable(w, t) {
			found = false
			return nil
		}
		b.T, b.Key = t, r.URL.Query().Get("pk")
		var err error
		b.Fields, err = s.loadRow(ctx, conn, t, b.Key)
		return err
	})
	if !found {
		return
	}
	v := view{Title: r.PathValue("table"), Current: r.PathValue("table"), Body: b}
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, r, "delete", v)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	var name string
	found := true
	err := s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
		t, ok := s.table(w, r, ctx, conn)
		if !ok || !s.editable(w, t) {
			found = false
			return nil
		}
		name = t.Name
		d := s.DB.Dialect()
		key := r.PostFormValue("pk")
		res, err := conn.ExecContext(ctx, "DELETE FROM "+d.Quote(t.Name)+" WHERE "+keyExpr(d, t.PK(), 1), key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.New(i18n.T("Row not found."))
		}
		i18n.Fprintf(s.Log, "quarry: row %s deleted from %s\n", key, t.Name)
		return nil
	})
	if !found {
		return
	}
	if err != nil {
		s.render(w, r, "message", view{Title: r.PathValue("table"), Current: r.PathValue("table"), Error: err.Error()})
		return
	}
	http.Redirect(w, r, "/t/"+name, http.StatusSeeOther)
}

// ── SQL console ─────────────────────────────────────────────────────────

type sqlBody struct {
	Query    string
	Write    bool
	Cols     []string
	Rows     [][]Cell
	More     bool
	Affected int64
	Ran      bool
	Took     string
}

var readVerbs = map[string]bool{"select": true, "show": true, "explain": true, "describe": true, "values": true}

// single trims a trailing semicolon and refuses a second statement.
func single(q string) (string, error) {
	q = strings.TrimSpace(q)
	q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	var quote byte
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == ';':
			return "", errors.New(i18n.T("One statement at a time."))
		}
	}
	if q == "" {
		return "", errors.New(i18n.T("Write a statement."))
	}
	return q, nil
}

func verb(q string) string {
	f := strings.Fields(q)
	if len(f) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimLeft(f[0], "("))
}

func (s *Server) sqlForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "sql", view{Title: "SQL", Current: "/sql", Body: sqlBody{}})
}

func (s *Server) sqlRun(w http.ResponseWriter, r *http.Request) {
	b := sqlBody{Query: r.PostFormValue("q"), Write: r.PostFormValue("write") == "1"}
	v := view{Title: "SQL", Current: "/sql"}
	q, err := single(b.Query)
	if err == nil && !readVerbs[verb(q)] && !b.Write {
		err = errors.New(i18n.T("This statement can change data: tick the confirmation box."))
	}
	if err == nil {
		start := time.Now()
		err = s.withConn(r, func(ctx context.Context, conn *sql.Conn) error {
			if readVerbs[verb(q)] {
				rows, err := conn.QueryContext(ctx, q)
				if err != nil {
					return err
				}
				defer rows.Close()
				b.Cols, b.Rows, b.More, err = scanAll(rows, sqlRows, 500)
				return err
			}
			res, err := conn.ExecContext(ctx, q)
			if err != nil {
				return err
			}
			b.Affected, _ = res.RowsAffected()
			i18n.Fprintf(s.Log, "quarry: SQL statement run (%s)\n", verb(q))
			return nil
		})
		b.Ran = err == nil
		b.Took = time.Since(start).Round(time.Millisecond).String()
	}
	if err != nil {
		v.Error = err.Error()
	}
	v.Body = b
	s.render(w, r, "sql", v)
}
