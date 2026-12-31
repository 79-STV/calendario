package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	minFreeMargin = 32 << 20 // margen de espacio libre que se deja en la tarjeta
	maxPageBytes  = 8 << 20
	maxParallel   = 2
)

type Server struct {
	token string
	addr  string // host:puerto en el que escucha

	mu   sync.Mutex
	root string // ruta de la carpeta roms elegida

	active   int64 // subidas y descargas en curso
	lastPing int64 // unix nano
	pinged   int32
	byeAt    int64 // unix nano, 0 si no hay aviso de cierre
	started  time.Time

	jobsMu sync.Mutex
	jobs   []*Job
	nextID int
	sem    chan struct{}
	client *http.Client
}

type Job struct {
	ID        int    `json:"id"`
	URL       string `json:"url"`
	Name      string `json:"name"`
	Sys       string `json:"sys"`
	State     string `json:"state"` // cola, descargando, listo, omitido, error, cancelado
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
	Err       string `json:"error,omitempty"`
	overwrite bool
	cancel    context.CancelFunc
}

func newServer(token, addr string) *Server {
	return &Server{
		token:   token,
		addr:    addr,
		started: time.Now(),
		sem:     make(chan struct{}, maxParallel),
		client: &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
				MaxIdleConns:          4,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 8 {
					return errors.New("demasiadas redirecciones")
				}
				return nil
			},
		},
	}
}

/* ---------- Seguridad: solo la ventana propia puede dar órdenes ---------- */

func (s *Server) hostOK(r *http.Request) bool {
	return r.Host == s.addr
}

func (s *Server) tokenOK(r *http.Request) bool {
	t := r.Header.Get("X-Token")
	if t == "" {
		t = r.URL.Query().Get("t")
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.hostOK(r) || !s.tokenOK(r) {
			http.Error(w, "no autorizado", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+s.addr {
				http.Error(w, "origen no permitido", http.StatusForbidden)
				return
			}
		}
		h(w, r)
	}
}

func (s *Server) handler(indexHTML string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || r.Method != http.MethodGet || !s.hostOK(r) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		io.WriteString(w, strings.Replace(indexHTML, "__X7_TOKEN__", s.token, 1))
	})
	mux.HandleFunc("/api/ping", s.guard(s.apiPing))
	mux.HandleFunc("/api/bye", s.guard(s.apiBye))
	mux.HandleFunc("/api/candidates", s.guard(s.apiCandidates))
	mux.HandleFunc("/api/root", s.guard(s.apiRoot))
	mux.HandleFunc("/api/scan", s.guard(s.apiScan))
	mux.HandleFunc("/api/exists", s.guard(s.apiExists))
	mux.HandleFunc("/api/file", s.guard(s.apiPutFile))
	mux.HandleFunc("/api/fetchlinks", s.guard(s.apiFetchLinks))
	mux.HandleFunc("/api/download", s.guard(s.apiDownload))
	mux.HandleFunc("/api/jobs", s.guard(s.apiJobs))
	mux.HandleFunc("/api/cancel", s.guard(s.apiCancel))
	mux.HandleFunc("/api/clear", s.guard(s.apiClear))
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		fail(w, 400, "petición no válida")
		return false
	}
	return true
}

/* ---------- Vida de la aplicación ---------- */

func (s *Server) apiPing(w http.ResponseWriter, r *http.Request) {
	atomic.StoreInt64(&s.lastPing, time.Now().UnixNano())
	atomic.StoreInt32(&s.pinged, 1)
	atomic.StoreInt64(&s.byeAt, 0)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiBye(w http.ResponseWriter, r *http.Request) {
	atomic.StoreInt64(&s.byeAt, time.Now().UnixNano())
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// shouldExit indica si ya se puede cerrar el programa (ventana cerrada y nada en curso).
func (s *Server) shouldExit(now time.Time) bool {
	if atomic.LoadInt64(&s.active) > 0 {
		return false
	}
	if atomic.LoadInt32(&s.pinged) == 0 {
		return now.Sub(s.started) > 90*time.Second
	}
	if b := atomic.LoadInt64(&s.byeAt); b != 0 && now.UnixNano()-b > int64(6*time.Second) {
		return true
	}
	return now.UnixNano()-atomic.LoadInt64(&s.lastPing) > int64(10*time.Minute)
}

/* ---------- Tarjeta ---------- */

func (s *Server) getRoot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.root
}

func (s *Server) apiCandidates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"candidates": findRomsFolders()})
}

func resolveRoot(p string) (string, error) {
	p = strings.TrimSpace(strings.Trim(strings.TrimSpace(p), `"`))
	if p == "" {
		return "", errors.New("escribe la ruta de la carpeta roms")
	}
	p = filepath.Clean(p)
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return "", errors.New("esa carpeta no existe")
	}
	if strings.EqualFold(filepath.Base(p), "roms") {
		return p, nil
	}
	c := filepath.Join(p, "roms")
	if st, err := os.Stat(c); err == nil && st.IsDir() {
		return c, nil
	}
	return "", errors.New("no encontré una carpeta roms ahí. Elige la unidad X7DATA o su carpeta roms")
}

func (s *Server) apiRoot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	root, err := resolveRoot(req.Path)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.mu.Lock()
	s.root = root
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"root": root, "free": freeSpace(root)})
}

func (s *Server) apiScan(w http.ResponseWriter, r *http.Request) {
	root := s.getRoot()
	if root == "" {
		fail(w, 400, "no hay tarjeta elegida")
		return
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		fail(w, 500, "no pude leer la tarjeta: "+err.Error())
		return
	}
	dirs := map[string]int{}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		n := 0
		if sub, err := os.ReadDir(filepath.Join(root, e.Name())); err == nil {
			n = len(sub)
		}
		dirs[strings.ToLower(e.Name())] = n
	}
	writeJSON(w, 200, map[string]any{"dirs": dirs, "free": freeSpace(root)})
}

// destPath arma la ruta final a partir del sistema y de la ruta relativa, ya validadas.
func (s *Server) destPath(sys, rel string) (string, error) {
	root := s.getRoot()
	if root == "" {
		return "", errors.New("no hay tarjeta elegida")
	}
	if !validSys(sys) {
		return "", errors.New("sistema no válido")
	}
	parts, err := splitRel(rel)
	if err != nil {
		return "", err
	}
	full := filepath.Join(append([]string{root, sys}, parts...)...)
	rp, err := filepath.Rel(root, full)
	if err != nil || rp == ".." || strings.HasPrefix(rp, ".."+string(filepath.Separator)) {
		return "", errors.New("ruta fuera de la carpeta roms")
	}
	return full, nil
}

func (s *Server) apiExists(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dest, err := s.destPath(q.Get("sys"), q.Get("rel"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	_, err = os.Lstat(dest)
	writeJSON(w, 200, map[string]bool{"exists": err == nil})
}

var errExists = errors.New("ya existe")

// saveStream guarda r en dest usando un archivo temporal, y lo renombra al terminar.
func (s *Server) saveStream(dest string, r io.Reader, size int64, overwrite bool, progress func(int64)) error {
	if !overwrite {
		if _, err := os.Lstat(dest); err == nil {
			return errExists
		}
	} else if st, err := os.Lstat(dest); err == nil && st.IsDir() {
		return errors.New("ya hay una carpeta con ese nombre")
	}
	if size > 0 {
		if free := freeSpace(s.getRoot()); free >= 0 && uint64(size)+minFreeMargin > uint64(free) {
			return fmt.Errorf("no hay espacio suficiente en la tarjeta (libres %s, hacen falta %s)", human(uint64(free)), human(uint64(size)))
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".x7part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	buf := make([]byte, 256<<10)
	var n int64
	for {
		m, rerr := r.Read(buf)
		if m > 0 {
			if _, werr := f.Write(buf[:m]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return werr
			}
			n += int64(m)
			if progress != nil {
				progress(int64(m))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if size > 0 && n != size {
		os.Remove(tmp)
		return fmt.Errorf("el archivo llegó incompleto (%d de %d bytes)", n, size)
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Server) apiPutFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		fail(w, 405, "método no permitido")
		return
	}
	q := r.URL.Query()
	dest, err := s.destPath(q.Get("sys"), q.Get("rel"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	atomic.AddInt64(&s.active, 1)
	defer atomic.AddInt64(&s.active, -1)
	err = s.saveStream(dest, r.Body, r.ContentLength, q.Get("overwrite") == "1", nil)
	switch {
	case errors.Is(err, errExists):
		fail(w, 409, "ya existe")
	case err != nil:
		fail(w, 500, err.Error())
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

/* ---------- Descargas ---------- */

func httpGetURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("el enlace debe empezar por http:// o https://")
	}
	return u, nil
}

func (s *Server) newRequest(ctx context.Context, u *url.URL) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) X7Loader/1.0")
	req.Header.Set("Accept", "*/*")
	return req, nil
}

func (s *Server) apiFetchLinks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := httpGetURL(req.URL)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	hreq, err := s.newRequest(ctx, u)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	resp, err := s.client.Do(hreq)
	if err != nil {
		fail(w, 502, "no pude abrir la página: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		fail(w, 502, fmt.Sprintf("la página respondió con el error %d", resp.StatusCode))
		return
	}
	final := resp.Request.URL
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "html") && !strings.HasPrefix(ct, "text/") {
		name := cleanName(filepath.Base(final.Path))
		writeJSON(w, 200, map[string]any{"links": []Link{{URL: final.String(), Name: name}}, "direct": true})
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		fail(w, 502, "se cortó la lectura de la página: "+err.Error())
		return
	}
	links := extractLinks(final, body)
	writeJSON(w, 200, map[string]any{"links": links, "direct": false})
}

func (s *Server) apiDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL       string `json:"url"`
		Sys       string `json:"sys"`
		Name      string `json:"name"`
		Overwrite bool   `json:"overwrite"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u, err := httpGetURL(req.URL)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if _, err := s.destPath(req.Sys, req.Name); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if strings.Contains(req.Name, "/") {
		fail(w, 400, "el nombre no puede llevar carpetas")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.jobsMu.Lock()
	s.nextID++
	j := &Job{ID: s.nextID, URL: u.String(), Name: req.Name, Sys: req.Sys, State: "cola", overwrite: req.Overwrite, cancel: cancel}
	s.jobs = append(s.jobs, j)
	s.jobsMu.Unlock()
	atomic.AddInt64(&s.active, 1)
	go s.runJob(ctx, j, u)
	writeJSON(w, 200, map[string]int{"id": j.ID})
}

func (s *Server) setJob(j *Job, f func()) {
	s.jobsMu.Lock()
	f()
	s.jobsMu.Unlock()
}

// stallReader corta la descarga si pasan 60 segundos sin recibir datos.
type stallReader struct {
	r     io.Reader
	timer *time.Timer
	d     time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.timer.Reset(s.d)
	}
	return n, err
}

func (s *Server) runJob(ctx context.Context, j *Job, u *url.URL) {
	defer atomic.AddInt64(&s.active, -1)
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		s.setJob(j, func() { j.State = "cancelado" })
		return
	}
	s.setJob(j, func() { j.State = "descargando" })

	finish := func(state, msg string) { s.setJob(j, func() { j.State = state; j.Err = msg }) }

	dest, err := s.destPath(j.Sys, j.Name)
	if err != nil {
		finish("error", err.Error())
		return
	}
	if !j.overwrite {
		if _, err := os.Lstat(dest); err == nil {
			finish("omitido", "ya estaba en la tarjeta")
			return
		}
	}
	dctx, dcancel := context.WithCancel(ctx)
	defer dcancel()
	req, err := s.newRequest(dctx, u)
	if err != nil {
		finish("error", err.Error())
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		finish("error", "no pude conectar: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		finish("error", fmt.Sprintf("el servidor respondió con el error %d", resp.StatusCode))
		return
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(ct, "text/html") {
		finish("error", "el enlace devolvió una página web, no un archivo (puede pedir un clic o una verificación en el navegador)")
		return
	}
	total := resp.ContentLength
	s.setJob(j, func() { j.Total = total })
	timer := time.AfterFunc(60*time.Second, dcancel)
	defer timer.Stop()
	body := &stallReader{r: resp.Body, timer: timer, d: 60 * time.Second}
	err = s.saveStream(dest, body, total, j.overwrite, func(n int64) {
		s.setJob(j, func() { j.Done += n })
	})
	switch {
	case ctx.Err() != nil:
		finish("cancelado", "")
	case errors.Is(err, errExists):
		finish("omitido", "ya estaba en la tarjeta")
	case err != nil && dctx.Err() != nil:
		finish("error", "la descarga se quedó sin datos durante 60 segundos")
	case err != nil:
		finish("error", err.Error())
	default:
		finish("listo", "")
	}
}

func (s *Server) apiJobs(w http.ResponseWriter, r *http.Request) {
	s.jobsMu.Lock()
	out := make([]Job, len(s.jobs))
	for i, j := range s.jobs {
		out[i] = *j
	}
	s.jobsMu.Unlock()
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	writeJSON(w, 200, map[string]any{"jobs": out})
}

func (s *Server) apiCancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int `json:"id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.jobsMu.Lock()
	for _, j := range s.jobs {
		if j.ID == req.ID && j.cancel != nil {
			j.cancel()
		}
	}
	s.jobsMu.Unlock()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) apiClear(w http.ResponseWriter, r *http.Request) {
	s.jobsMu.Lock()
	keep := s.jobs[:0]
	for _, j := range s.jobs {
		if j.State == "cola" || j.State == "descargando" {
			keep = append(keep, j)
		}
	}
	s.jobs = keep
	s.jobsMu.Unlock()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

/* ---------- Utilidades ---------- */

func human(n uint64) string {
	f := float64(n)
	switch {
	case n >= 1<<30:
		return strconv.FormatFloat(f/(1<<30), 'f', 2, 64) + " GB"
	case n >= 1<<20:
		return strconv.FormatFloat(f/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatFloat(f/(1<<10), 'f', 0, 64) + " KB"
	}
	return strconv.FormatUint(n, 10) + " B"
}

func newListener() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
