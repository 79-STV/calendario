# Cargador de juegos X7

Programa para Windows (`CargadorX7.exe`) que clasifica, descarga y copia juegos a la tarjeta de una consola R36SX/SF3000/GB350 con firmware [X7 Game](https://github.com/MarsInsanity/X7Game), en la carpeta correcta de cada sistema.

- Clasifica por extensión y muestra un mapa de carpetas de `roms/`.
- Copia archivos y carpetas (juegos de varios archivos como `.cue` + `.bin`).
- Gestor de descargas: enlaces directos o una página de la que extraer enlaces.
- Comprueba el espacio libre y no sobrescribe sin que lo pidas.
- Rechaza lo que la consola no ejecuta (DS, 3DS, N64, GameCube/Wii, Switch, PSP, Dreamcast).

Las instrucciones de uso están en [LEEME.txt](LEEME.txt).

## Compilar

Requiere Go 1.22 o superior.

```sh
./build.sh          # pruebas + dist/CargadorX7.exe (Windows 64 bits)
go test ./...       # solo las pruebas del servidor
node tests/e2e.mjs <ruta-a-chrome-headless-shell>   # prueba completa con navegador
```

En Windows, sin `build.sh`:

```powershell
go build -ldflags "-s -w -H=windowsgui" -o CargadorX7.exe .
```

## Cómo funciona

El `.exe` incrusta la interfaz (`ui/index.html`) y levanta un servidor solo en `127.0.0.1` con una clave aleatoria por ejecución. Abre la interfaz en una ventana de aplicación de Edge o Chrome. El servidor escribe únicamente dentro de la carpeta `roms` elegida y valida cada nombre de archivo.

## Estado

La lógica de copia, descarga y seguridad y la interfaz tienen pruebas automáticas. La parte propia de Windows (abrir la ventana, detectar unidades, leer el espacio libre) está compilada pero no se probó en un Windows real.

## Uso responsable

Usa el gestor de descargas solo con archivos que tengas derecho a descargar: juegos gratuitos, shareware, homebrew o copias de tus propios juegos.
