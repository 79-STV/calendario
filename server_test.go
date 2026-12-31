package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = "tok123"

type env struct {
	t    *testing.T
	s    *Server
	ts   *httptest.Server
	root string
	host string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "roms")
	if err := os.MkdirAll(filepath.Join(root, "gba"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root}
	// El servidor necesita conocer su dirección real, así que se crea antes el listener.
	e.ts = httptest.NewUnstartedServer(nil)
	e.host = e.ts.Listener.Addr().String()
	e.s = newServer(testToken, e.host)
	e.ts.Config.Handler = e.s.handler("<html>__X7_TOKEN__</html>")
	e.ts.Start()
	t.Cleanup(e.ts.Close)
	return e
}

func (e *env) do(method, path string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, body)
	req.Header.Set("X-Token", testToken)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) postJSON(path string, v any) (*http.Response, map[string]any) {
	b, _ := json.Marshal(v)
	resp, raw := e.do("POST", path, bytes.NewReader(b), map[string]string{"Content-Type": "application/json"})
	var m map[string]any
	json.Unmarshal(raw, &m)
	return resp, m
}

func (e *env) useRoot() {
	e.t.Helper()
	resp, m := e.postJSON("/api/root", map[string]string{"path": e.root})
	if resp.StatusCode != 200 {
		e.t.Fatalf("root: %v", m)
	}
}

func TestSecurity(t *testing.T) {
	e := newEnv(t)
	// sin token
	resp, _ := e.do("GET", "/api/ping", nil, map[string]string{"X-Token": ""})
	if resp.StatusCode != 403 {
		t.Errorf("sin token debe dar 403, dio %d", resp.StatusCode)
	}
	// token malo
	resp, _ = e.do("GET", "/api/ping", nil, map[string]string{"X-Token": "otro"})
	if resp.StatusCode != 403 {
		t.Errorf("token malo debe dar 403, dio %d", resp.StatusCode)
	}
	// host distinto (DNS rebinding)
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/ping", nil)
	req.Host = "evil.example.com"
	req.Header.Set("X-Token", testToken)
	r2, _ := http.DefaultClient.Do(req)
	if r2.StatusCode != 403 {
		t.Errorf("host ajeno debe dar 403, dio %d", r2.StatusCode)
	}
	r2.Body.Close()
	// origen ajeno en POST
	resp, _ = e.do("POST", "/api/root", strings.NewReader(`{"path":"x"}`), map[string]string{"Origin": "http://evil.example.com"})
	if resp.StatusCode != 403 {
		t.Errorf("origen ajeno debe dar 403, dio %d", resp.StatusCode)
	}
	// token por parámetro (para sendBeacon)
	resp, _ = e.do("GET", "/api/ping?t="+testToken, nil, map[string]string{"X-Token": ""})
	if resp.StatusCode != 200 {
		t.Errorf("token en query debe valer, dio %d", resp.StatusCode)
	}
	// la página inyecta el token
	resp, body := e.do("GET", "/", nil, map[string]string{"X-Token": ""})
	if resp.StatusCode != 200 || !strings.Contains(string(body), testToken) {
		t.Errorf("la página debe llevar el token: %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("falta CSP")
	}
	resp, _ = e.do("GET", "/otra", nil, nil)
	if resp.StatusCode != 404 {
		t.Errorf("ruta desconocida debe dar 404")
	}
}

func TestRootResolution(t *testing.T) {
	e := newEnv(t)
	parent := filepath.Dir(e.root)
	cases := []struct {
		path string
		ok   bool
	}{
		{e.root, true},
		{parent, true}, // contiene roms/
		{`"` + e.root + `"`, true},
		{filepath.Join(parent, "noexiste"), false},
		{"", false},
		{t.TempDir(), false}, // existe pero sin roms
	}
	for _, c := range cases {
		resp, m := e.postJSON("/api/root", map[string]string{"path": c.path})
		if (resp.StatusCode == 200) != c.ok {
			t.Errorf("path %q: esperaba ok=%v, status %d %v", c.path, c.ok, resp.StatusCode, m)
		}
	}
}

func TestPutFile(t *testing.T) {
	e := newEnv(t)
	// sin tarjeta elegida
	resp, _ := e.do("PUT", "/api/file?sys=gba&rel=a.gba", strings.NewReader("hola"), nil)
	if resp.StatusCode != 400 {
		t.Errorf("sin tarjeta debe fallar, dio %d", resp.StatusCode)
	}
	e.useRoot()

	put := func(q string, body string) (int, string) {
		resp, b := e.do("PUT", "/api/file?"+q, strings.NewReader(body), nil)
		return resp.StatusCode, string(b)
	}
	if c, b := put("sys=gba&rel=Emerald.gba", "12345"); c != 200 {
		t.Fatalf("subida normal: %d %s", c, b)
	}
	got, _ := os.ReadFile(filepath.Join(e.root, "gba", "Emerald.gba"))
	if string(got) != "12345" {
		t.Errorf("contenido: %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.root, "gba", "Emerald.gba.x7part")); err == nil {
		t.Errorf("quedó el archivo temporal")
	}
	// existente no se pisa
	if c, _ := put("sys=gba&rel=Emerald.gba", "otro"); c != 409 {
		t.Errorf("existente debe dar 409, dio %d", c)
	}
	got, _ = os.ReadFile(filepath.Join(e.root, "gba", "Emerald.gba"))
	if string(got) != "12345" {
		t.Errorf("se pisó el archivo: %q", got)
	}
	// con overwrite sí
	if c, b := put("sys=gba&rel=Emerald.gba&overwrite=1", "nuevo"); c != 200 {
		t.Errorf("overwrite: %d %s", c, b)
	}
	got, _ = os.ReadFile(filepath.Join(e.root, "gba", "Emerald.gba"))
	if string(got) != "nuevo" {
		t.Errorf("no se sobrescribió: %q", got)
	}
	// carpeta con subcarpetas, sistema nuevo
	if c, b := put("sys=psx&rel="+url.QueryEscape("Tomb Raider/TR.cue"), "cue"); c != 200 {
		t.Errorf("subcarpeta: %d %s", c, b)
	}
	if _, err := os.Stat(filepath.Join(e.root, "psx", "Tomb Raider", "TR.cue")); err != nil {
		t.Errorf("no se creó la subcarpeta: %v", err)
	}
	// intentos de salir de la carpeta
	bad := []string{
		"sys=gba&rel=" + url.QueryEscape("../evil.gba"),
		"sys=gba&rel=" + url.QueryEscape("a/../../evil.gba"),
		"sys=gba&rel=" + url.QueryEscape("..\\evil.gba"),
		"sys=gba&rel=" + url.QueryEscape("C:\\evil.gba"),
		"sys=gba&rel=" + url.QueryEscape("/etc/passwd"),
		"sys=..&rel=evil.gba",
		"sys=" + url.QueryEscape("../x") + "&rel=evil.gba",
		"sys=GBA&rel=a.gba",
		"sys=&rel=a.gba",
		"sys=gba&rel=",
		"sys=gba&rel=" + url.QueryEscape("con.gba"),
		"sys=gba&rel=" + url.QueryEscape("nombre."),
		"sys=gba&rel=" + url.QueryEscape("a:b.gba"),
		"sys=gba&rel=" + url.QueryEscape("a/b/c/d/e/f/g/h/i/j.gba"),
	}
	for _, q := range bad {
		if c, _ := put(q, "x"); c != 400 {
			t.Errorf("%q debía rechazarse (400), dio %d", q, c)
		}
	}
	// nada fuera de la carpeta roms
	parent := filepath.Dir(e.root)
	ents, _ := os.ReadDir(parent)
	if len(ents) != 1 || ents[0].Name() != "roms" {
		t.Errorf("se escribió fuera de roms: %v", ents)
	}
	// método incorrecto
	resp, _ = e.do("POST", "/api/file?sys=gba&rel=a.gba", strings.NewReader("x"), nil)
	if resp.StatusCode != 405 {
		t.Errorf("POST en /api/file debe dar 405")
	}
}

func TestIncompleteUploadLeavesNothing(t *testing.T) {
	e := newEnv(t)
	e.useRoot()
	// Content-Length 10 pero se envían 3 bytes: la conexión falla
	req, _ := http.NewRequest("PUT", e.ts.URL+"/api/file?sys=gba&rel=cut.gba", io.NopCloser(strings.NewReader("abc")))
	req.ContentLength = 10
	req.Header.Set("X-Token", testToken)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	ents, _ := os.ReadDir(filepath.Join(e.root, "gba"))
	for _, x := range ents {
		t.Errorf("no debía quedar nada, quedó %s", x.Name())
	}
}

func TestScanAndExists(t *testing.T) {
	e := newEnv(t)
	e.useRoot()
	os.WriteFile(filepath.Join(e.root, "gba", "A.gba"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(e.root, "SNES"), 0o755)
	_, b := e.do("GET", "/api/scan", nil, nil)
	var m struct {
		Dirs map[string]int `json:"dirs"`
		Free int64          `json:"free"`
	}
	json.Unmarshal(b, &m)
	if m.Dirs["gba"] != 1 || m.Dirs["snes"] != 0 {
		t.Errorf("scan: %+v", m)
	}
	if m.Free <= 0 {
		t.Errorf("espacio libre no válido: %d", m.Free)
	}
	_, b = e.do("GET", "/api/exists?sys=gba&rel=A.gba", nil, nil)
	if !strings.Contains(string(b), "true") {
		t.Errorf("exists: %s", b)
	}
	_, b = e.do("GET", "/api/exists?sys=gba&rel=B.gba", nil, nil)
	if !strings.Contains(string(b), "false") {
		t.Errorf("exists: %s", b)
	}
}

func waitJobs(t *testing.T, e *env, n int) []Job {
	t.Helper()
	for i := 0; i < 100; i++ {
		_, b := e.do("GET", "/api/jobs", nil, nil)
		var m struct{ Jobs []Job }
		json.Unmarshal(b, &m)
		done := 0
		for _, j := range m.Jobs {
			if j.State != "cola" && j.State != "descargando" {
				done++
			}
		}
		if len(m.Jobs) >= n && done == len(m.Jobs) {
			return m.Jobs
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("las descargas no terminaron")
	return nil
}

func TestDownloadsAndLinks(t *testing.T) {
	e := newEnv(t)
	e.useRoot()
	payload := strings.Repeat("ROMDATA", 5000)
	mux := http.NewServeMux()
	mux.HandleFunc("/files/game.gba", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, payload)
	})
	mux.HandleFunc("/files/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/game.gba", http.StatusFound)
	})
	mux.HandleFunc("/files/page.zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>captcha</html>")
	})
	mux.HandleFunc("/files/missing.gba", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("/files/slow.gba", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	mux.HandleFunc("/index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>
		<a href="files/game.gba">Juego</a>
		<a href='/files/Super%20Game.sfc'>Otro</a>
		<a href=files/readme.txt>texto</a>
		<a href="#top">ancla</a><a href="javascript:void(0)">js</a>
		<a href="mailto:a@b.c">mail</a>
		<a href="files/game.gba">repetido</a>
		<a href="https://other.example/x/cart.p8.png?dl=1">cartucho</a>
		<a href="ftp://x/y.gba">ftp</a>
		</body></html>`)
	})
	src := httptest.NewServer(mux)
	defer src.Close()

	// buscar enlaces en una página
	resp, m := e.postJSON("/api/fetchlinks", map[string]string{"url": src.URL + "/index.html"})
	if resp.StatusCode != 200 {
		t.Fatalf("fetchlinks: %v", m)
	}
	links, _ := m["links"].([]any)
	var names []string
	for _, l := range links {
		names = append(names, l.(map[string]any)["name"].(string))
	}
	want := []string{"game.gba", "Super Game.sfc", "cart.p8.png"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("enlaces: %v, esperaba %v", names, want)
	}
	// enlace directo a un archivo
	resp, m = e.postJSON("/api/fetchlinks", map[string]string{"url": src.URL + "/files/game.gba"})
	if resp.StatusCode != 200 || m["direct"] != true {
		t.Errorf("directo: %d %v", resp.StatusCode, m)
	}
	// esquema no permitido y página inexistente
	if resp, _ := e.postJSON("/api/fetchlinks", map[string]string{"url": "file:///etc/passwd"}); resp.StatusCode != 400 {
		t.Errorf("file:// debe rechazarse")
	}
	if resp, _ := e.postJSON("/api/fetchlinks", map[string]string{"url": src.URL + "/files/missing.gba"}); resp.StatusCode != 502 {
		t.Errorf("404 remoto debe dar 502, dio %d", resp.StatusCode)
	}

	// descargas
	dls := []map[string]any{
		{"url": src.URL + "/files/game.gba", "sys": "gba", "name": "game.gba"},
		{"url": src.URL + "/files/redir", "sys": "gba", "name": "viaredir.gba"},
		{"url": src.URL + "/files/page.zip", "sys": "mame", "name": "page.zip"},
		{"url": src.URL + "/files/missing.gba", "sys": "gba", "name": "missing.gba"},
	}
	for _, d := range dls {
		if resp, m := e.postJSON("/api/download", d); resp.StatusCode != 200 {
			t.Fatalf("download %v: %v", d, m)
		}
	}
	jobs := waitJobs(t, e, 4)
	st := map[string]Job{}
	for _, j := range jobs {
		st[j.Name] = j
	}
	if st["game.gba"].State != "listo" || st["viaredir.gba"].State != "listo" {
		t.Errorf("deberían estar listos: %+v %+v", st["game.gba"], st["viaredir.gba"])
	}
	got, _ := os.ReadFile(filepath.Join(e.root, "gba", "game.gba"))
	if string(got) != payload {
		t.Errorf("contenido descargado incorrecto (%d bytes)", len(got))
	}
	if st["page.zip"].State != "error" || !strings.Contains(st["page.zip"].Err, "página web") {
		t.Errorf("una página HTML no debe guardarse como juego: %+v", st["page.zip"])
	}
	if _, err := os.Stat(filepath.Join(e.root, "mame", "page.zip")); err == nil {
		t.Errorf("se guardó una página HTML")
	}
	if st["missing.gba"].State != "error" || !strings.Contains(st["missing.gba"].Err, "404") {
		t.Errorf("404: %+v", st["missing.gba"])
	}
	// segunda descarga del mismo archivo: omitida, sin pisar
	os.WriteFile(filepath.Join(e.root, "gba", "game.gba"), []byte("local"), 0o644)
	e.postJSON("/api/clear", map[string]any{})
	e.postJSON("/api/download", dls[0])
	jobs = waitJobs(t, e, 1)
	if jobs[len(jobs)-1].State != "omitido" {
		t.Errorf("debía omitirse: %+v", jobs[len(jobs)-1])
	}
	got, _ = os.ReadFile(filepath.Join(e.root, "gba", "game.gba"))
	if string(got) != "local" {
		t.Errorf("se pisó un archivo existente")
	}
	// con overwrite se reemplaza
	d := map[string]any{"url": src.URL + "/files/game.gba", "sys": "gba", "name": "game.gba", "overwrite": true}
	e.postJSON("/api/clear", map[string]any{})
	e.postJSON("/api/download", d)
	waitJobs(t, e, 1)
	got, _ = os.ReadFile(filepath.Join(e.root, "gba", "game.gba"))
	if string(got) != payload {
		t.Errorf("overwrite no reemplazó")
	}
	// validaciones de la petición
	for _, bad := range []map[string]any{
		{"url": "file:///etc/passwd", "sys": "gba", "name": "a.gba"},
		{"url": src.URL + "/x", "sys": "../x", "name": "a.gba"},
		{"url": src.URL + "/x", "sys": "gba", "name": "../a.gba"},
		{"url": src.URL + "/x", "sys": "gba", "name": "sub/a.gba"},
		{"url": src.URL + "/x", "sys": "gba", "name": ""},
	} {
		if resp, _ := e.postJSON("/api/download", bad); resp.StatusCode != 400 {
			t.Errorf("%v debía rechazarse, dio %d", bad, resp.StatusCode)
		}
	}
	// cancelar una descarga lenta
	e.postJSON("/api/clear", map[string]any{})
	_, m = e.postJSON("/api/download", map[string]any{"url": src.URL + "/files/slow.gba", "sys": "gba", "name": "slow.gba"})
	id := int(m["id"].(float64))
	time.Sleep(150 * time.Millisecond)
	e.postJSON("/api/cancel", map[string]any{"id": id})
	jobs = waitJobs(t, e, 1)
	if jobs[len(jobs)-1].State != "cancelado" {
		t.Errorf("debía cancelarse: %+v", jobs[len(jobs)-1])
	}
	ents, _ := os.ReadDir(filepath.Join(e.root, "gba"))
	for _, x := range ents {
		if strings.HasSuffix(x.Name(), ".x7part") || x.Name() == "slow.gba" {
			t.Errorf("quedó basura de la descarga cancelada: %s", x.Name())
		}
	}
}

func TestShouldExit(t *testing.T) {
	s := newServer("t", "127.0.0.1:1")
	now := time.Now()
	if s.shouldExit(now) {
		t.Error("recién iniciado no debe cerrar")
	}
	if !s.shouldExit(now.Add(2 * time.Minute)) {
		t.Error("sin ventana tras 90 s debe cerrar")
	}
	s.apiPingForTest()
	if s.shouldExit(time.Now().Add(time.Minute)) {
		t.Error("con latido reciente no debe cerrar")
	}
	s.byeAt = time.Now().Add(-10 * time.Second).UnixNano()
	if !s.shouldExit(time.Now()) {
		t.Error("tras aviso de cierre debe cerrar")
	}
	s.active = 1
	if s.shouldExit(time.Now()) {
		t.Error("con descargas activas no debe cerrar")
	}
}

func (s *Server) apiPingForTest() {
	s.lastPing = time.Now().UnixNano()
	s.pinged = 1
}

func TestNamesAndLinks(t *testing.T) {
	for _, ok := range []string{"a.gba", "Super Mario (USA) [!].sfc", "ñandú.zip", "a b.p8.png"} {
		if err := checkSegment(ok); err != nil {
			t.Errorf("%q debía valer: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a:b", "a*b", "a?b", "a\x00b", "NUL", "nul.txt", "COM1.gba", "x.", "x ", strings.Repeat("a", 201)} {
		if err := checkSegment(bad); err == nil {
			t.Errorf("%q debía rechazarse", bad)
		}
	}
	if cleanName(`a<b>:c.gba`) != "a_b__c.gba" || cleanName("..") != "descarga" || cleanName("con.gba") != "_con.gba" {
		t.Errorf("cleanName: %q %q %q", cleanName(`a<b>:c.gba`), cleanName(".."), cleanName("con.gba"))
	}
	if !isGameName("A.GBA") || !isGameName("x.p8.png") || isGameName("x.png") || isGameName("noext") || isGameName("x.html") {
		t.Errorf("isGameName")
	}
	if _, err := resolveRoot(""); err == nil {
		t.Errorf("resolveRoot vacío")
	}
	if human(1536) != "2 KB" && human(1536) != "1 KB" {
		t.Errorf("human: %s", human(1536))
	}
}
