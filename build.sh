#!/bin/sh
# Genera dist/CargadorX7.exe (Windows 64 bits). Requiere Go 1.22 o superior.
set -e
cd "$(dirname "$0")"
go test ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H=windowsgui" -o dist/CargadorX7.exe .
(cd dist && sha256sum CargadorX7.exe > CargadorX7.exe.sha256)
echo "Listo: dist/CargadorX7.exe"
