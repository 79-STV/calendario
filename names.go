package main

import (
	"errors"
	"regexp"
	"strings"
)

// Reglas de nombres válidos para exFAT/FAT32/NTFS. Todo lo que se escribe en la
// tarjeta pasa por aquí para impedir rutas fuera de roms/<sistema>/.

var (
	badChars   = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	sysPattern = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	reserved   = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
		"com6": true, "com7": true, "com8": true, "com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
		"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	}
)

const maxDepth = 8

func checkSegment(s string) error {
	if s == "" || s == "." || s == ".." {
		return errors.New("nombre no válido")
	}
	if len(s) > 200 {
		return errors.New("nombre demasiado largo")
	}
	if badChars.MatchString(s) {
		return errors.New("el nombre tiene caracteres que la tarjeta no admite")
	}
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
		return errors.New("el nombre no puede terminar en punto o espacio")
	}
	base := strings.ToLower(strings.SplitN(s, ".", 2)[0])
	if reserved[base] {
		return errors.New("nombre reservado de Windows")
	}
	return nil
}

func splitRel(rel string) ([]string, error) {
	if rel == "" {
		return nil, errors.New("falta el nombre del archivo")
	}
	parts := strings.Split(rel, "/")
	if len(parts) > maxDepth {
		return nil, errors.New("demasiadas subcarpetas")
	}
	for _, p := range parts {
		if err := checkSegment(p); err != nil {
			return nil, err
		}
	}
	return parts, nil
}

func validSys(s string) bool { return sysPattern.MatchString(s) }

// cleanName vuelve válido un nombre cualquiera (por ejemplo, sacado de una URL).
func cleanName(s string) string {
	s = badChars.ReplaceAllString(s, "_")
	s = strings.TrimRight(strings.TrimSpace(s), ". ")
	if len(s) > 200 {
		s = s[:200]
	}
	if s == "" || s == "." || s == ".." {
		return "descarga"
	}
	if reserved[strings.ToLower(strings.SplitN(s, ".", 2)[0])] {
		s = "_" + s
	}
	return s
}
