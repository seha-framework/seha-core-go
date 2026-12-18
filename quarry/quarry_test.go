package quarry

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
)

var schemas = map[string][]string{
	"sqlite": {
		`CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT, rank INTEGER, api_token TEXT)`,
		`CREATE TABLE seha_refresh (hash TEXT PRIMARY KEY, subject TEXT)`,
	},
	"mysql": {
		`CREATE TABLE notes (id varchar(36) PRIMARY KEY, title varchar(200) NOT NULL, body text, "rank" int, api_token text) ENGINE=InnoDB`,
		`CREATE TABLE seha_refresh (hash varchar(64) PRIMARY KEY, subject text) ENGINE=InnoDB`,
	},
}

func openDB(t *testing.T, driver string) *data.DB {
	t.Helper()
	var c config.Database
	root := t.TempDir()
	switch driver {
	case "sqlite":
		c = config.Database{Driver: "sqlite", URL: "sqlite:var/q.sqlite"}
	case "mysql":
		u := os.Getenv("SEHA_TEST_MYSQL_URL")
		if u == "" {
			t.Skip("SEHA_TEST_MYSQL_URL not set")
		}
		c = config.Database{Driver: "mysql", URL: u}
	}
	db, err := data.Open(root, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.ExecContext(ctx, `DROP TABLE IF EXISTS notes`)
	conn.ExecContext(ctx, `DROP TABLE IF EXISTS seha_refresh`)
	for _, q := range schemas[driver] {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	conn.ExecContext(ctx, `INSERT INTO notes (id, title, body, api_token) VALUES ('n1', '100% _done_', NULL, 'tok-secret'), ('n2', 'other', 'x', 'tok2')`)
	conn.ExecContext(ctx, `INSERT INTO seha_refresh (hash, subject) VALUES ('h1', 'a1')`)
	return db
}

type client struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (c *client) do(method, path string, form url.Values, hdr ...string) (int, string) {
	c.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, c.base+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	res, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func start(t *testing.T, driver string) (*client, *Server, string) {
	t.Helper()
	db := openDB(t, driver)
	s := &Server{DB: db, Database: "test", Log: io.Discard}
	ln, link, err := s.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Serve(ctx, ln)
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(link)
	return &client{t: t, base: u.Scheme + "://" + u.Host, c: &http.Client{Jar: jar}}, s, u.RequestURI()
}

func TestAccess(t *testing.T) {
	c, s, link := start(t, "sqlite")
	if code, _ := c.do("GET", "/", nil); code != 403 {
		t.Fatalf("no cookie: %d", code)
	}
	if code, _ := c.do("GET", "/?k=wrong", nil); code != 403 {
		t.Fatalf("wrong link: %d", code)
	}
	if code, _ := c.do("GET", link, nil, "Host", "evil.example:80"); code != 403 {
		t.Fatalf("foreign host: %d", code)
	}
	code, body := c.do("GET", link, nil)
	if code != 200 || !strings.Contains(body, "notes") {
		t.Fatalf("link: %d %s", code, body)
	}
	other := &client{t: t, base: c.base, c: &http.Client{}}
	if code, _ := other.do("GET", link, nil); code != 403 {
		t.Fatalf("link reused: %d", code)
	}
	form := url.Values{"q": {"SELECT 1"}}
	if code, _ := c.do("POST", "/sql", form); code != 403 {
		t.Fatalf("POST without CSRF: %d", code)
	}
	form.Set("_csrf", s.csrf)
	if code, _ := c.do("POST", "/sql", form, "Origin", "http://evil.example"); code != 403 {
		t.Fatalf("cross origin: %d", code)
	}
	if code, _ := c.do("POST", "/sql", form, "Sec-Fetch-Site", "cross-site"); code != 403 {
		t.Fatalf("cross site: %d", code)
	}
	code, body = c.do("POST", "/sql", form, "Origin", s.origin)
	if code != 200 || !strings.Contains(body, "<td class=\"mono\">1</td>") {
		t.Fatalf("console: %d %s", code, body)
	}
}

func TestRows(t *testing.T) {
	for _, driver := range []string{"sqlite", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			c, s, link := start(t, driver)
			c.do("GET", link, nil)
			code, body := c.do("GET", "/t/notes", nil)
			if code != 200 || !strings.Contains(body, "100% _done_") || strings.Contains(body, "tok-secret") {
				t.Fatalf("browse: %d %s", code, body)
			}
			if _, body := c.do("GET", "/t/notes?col=title&q="+url.QueryEscape("% _"), nil); !strings.Contains(body, "100% _done_") || strings.Contains(body, ">other<") {
				t.Errorf("filter with wildcards: %s", body)
			}
			if _, body := c.do("GET", "/t/notes?col=title&q=%25", nil); strings.Contains(body, ">other<") {
				t.Errorf("%% matched everything")
			}
			if code, _ := c.do("GET", "/t/missing", nil); code != 404 {
				t.Errorf("unknown table: %d", code)
			}
			if code, _ := c.do("GET", "/t/notes?sort=title;drop", nil); code != 200 {
				t.Errorf("bad sort: %d", code)
			}

			add := url.Values{"_csrf": {s.csrf}, "pk": {""}, "v_id": {"n3"}, "v_title": {"it's \"new\""}, "null_body": {"1"}}
			if code, body := c.do("POST", "/t/notes/edit", add); code != 200 || !strings.Contains(body, "it&#39;s &#34;new&#34;") {
				t.Fatalf("insert: %d %s", code, body)
			}
			upd := url.Values{"_csrf": {s.csrf}, "pk": {"n3"}, "v_title": {"renamed"}, "o_title": {"it's \"new\""},
				"v_body": {""}, "o_body": {""}, "onull_body": {"1"}, "null_body": {"1"}, "v_rank": {"7"}, "o_rank": {""}, "onull_rank": {"1"}}
			if code, body := c.do("POST", "/t/notes/edit", upd); code != 200 || !strings.Contains(body, "renamed") {
				t.Fatalf("update: %d %s", code, body)
			}
			var title string
			var rank int
			ctx := context.Background()
			conn, _ := s.DB.Conn(ctx)
			conn.QueryRowContext(ctx, `SELECT title, "rank" FROM notes WHERE id = 'n3'`).Scan(&title, &rank)
			conn.Close()
			if title != "renamed" || rank != 7 {
				t.Errorf("stored: %q %d", title, rank)
			}
			if code, body := c.do("POST", "/t/notes/edit", url.Values{"_csrf": {s.csrf}, "pk": {"n1"}, "v_title": {""}, "null_title": {"1"}, "o_title": {"100% _done_"}}); code != 422 {
				t.Errorf("NOT NULL violation: %d %s", code, body)
			}
			if code, _ := c.do("POST", "/t/notes/delete", url.Values{"_csrf": {s.csrf}, "pk": {"n3"}}); code != 200 {
				t.Errorf("delete: %d", code)
			}
			if _, body := c.do("GET", "/t/notes", nil); strings.Contains(body, "renamed") {
				t.Error("row not deleted")
			}
			if code, _ := c.do("POST", "/t/seha_refresh/delete", url.Values{"_csrf": {s.csrf}, "pk": {"h1"}}); code != 403 {
				t.Errorf("seha table writable: %d", code)
			}
			if _, body := c.do("GET", "/t/seha_refresh", nil); strings.Contains(body, ">h1<") {
				t.Error("secret column shown")
			}
		})
	}
}

func TestConsole(t *testing.T) {
	c, s, link := start(t, "sqlite")
	c.do("GET", link, nil)
	run := func(q string, write bool) (int, string) {
		f := url.Values{"_csrf": {s.csrf}, "q": {q}}
		if write {
			f.Set("write", "1")
		}
		return c.do("POST", "/sql", f)
	}
	if code, _ := run("DELETE FROM notes", false); code != 422 {
		t.Errorf("write without confirmation: %d", code)
	}
	if code, _ := run("SELECT 1; DELETE FROM notes", true); code != 422 {
		t.Errorf("two statements: %d", code)
	}
	if code, body := run("SELECT ';' AS x;", false); code != 200 || !strings.Contains(body, ">;<") {
		t.Errorf("quoted semicolon: %d %s", code, body)
	}
	if code, body := run("UPDATE notes SET rank = 1", true); code != 200 || !strings.Contains(body, "2 ") {
		t.Errorf("confirmed write: %d %s", code, body)
	}
}

func TestSecretNames(t *testing.T) {
	for n, want := range map[string]bool{"password_hash": true, "hash": true, "api_token": true, "secret": true, "keys": false, "hashtag": false, "title": false, "key": true} {
		if IsSecret(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}
