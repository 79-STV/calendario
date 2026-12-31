package main

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

type Link struct {
	URL  string `json:"url"`
	Name string `json:"name"`
}

var hrefRe = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)

// Extensiones de archivos de juego que se muestran al buscar enlaces en una página.
var gameExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`nes unf unif fds qd sfc smc swc fig gb gbc gba min vb vboy mgw sms md gen smd gg sg 32x
		pce sgx ngp ngc ws wsc sv a26 a52 a78 lnx atr xex xfd atx car st msa col cv int vec chf mx1 mx2 tzx z80 szx cdt cpr
		d64 t64 g64 crt x64 adf adz dms hdf 2d 88d dosz scummvm pbp mcs pss gme mcd p8 tic nx hex arduboy ch8 sc8 xo8 vaporbin
		zip 7z rar chd iso cue bin img m3u ipf d88 tap sna prg dsk rom`) {
		gameExts[e] = true
	}
}

func isGameName(name string) bool {
	n := strings.ToLower(name)
	if strings.HasSuffix(n, ".p8.png") {
		return true
	}
	i := strings.LastIndex(n, ".")
	if i < 0 {
		return false
	}
	return gameExts[n[i+1:]]
}

// extractLinks devuelve los enlaces de la página que apuntan a archivos de juego.
func extractLinks(base *url.URL, page []byte) []Link {
	seen := map[string]bool{}
	var out []Link
	for _, m := range hrefRe.FindAllSubmatch(page, -1) {
		raw := string(m[1])
		if raw == "" {
			raw = string(m[2])
		}
		if raw == "" {
			raw = string(m[3])
		}
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(strings.ToLower(raw), "javascript:") {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		u = base.ResolveReference(u)
		if u.Scheme != "http" && u.Scheme != "https" {
			continue
		}
		u.Fragment = ""
		name, err := url.PathUnescape(path.Base(u.Path))
		if err != nil {
			name = path.Base(u.Path)
		}
		if !isGameName(name) {
			continue
		}
		s := u.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, Link{URL: s, Name: cleanName(name)})
		if len(out) >= 3000 {
			break
		}
	}
	return out
}
