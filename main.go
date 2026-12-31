package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"time"
)

//go:embed ui/index.html
var indexHTML string

func main() {
	var tok [16]byte
	if _, err := rand.Read(tok[:]); err != nil {
		fatal("No pude generar la clave de seguridad: " + err.Error())
	}
	ln, err := newListener()
	if err != nil {
		fatal("No pude abrir el puerto local: " + err.Error())
	}
	s := newServer(hex.EncodeToString(tok[:]), ln.Addr().String())
	srv := &http.Server{Handler: s.handler(indexHTML), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fatal("El servidor local se detuvo: " + err.Error())
		}
	}()
	url := "http://" + ln.Addr().String() + "/"
	if os.Getenv("X7_NO_LAUNCH") != "" {
		fmt.Println(url)
		fmt.Println("token=" + s.token)
	} else {
		openWindow(url)
	}
	for {
		time.Sleep(time.Second)
		if s.shouldExit(time.Now()) {
			os.Exit(0)
		}
	}
}
