//go:build !windows

package main

import (
	"fmt"
	"os"
	"syscall"
)

// Versión para probar en Linux o macOS. El programa final es el de Windows.

func freeSpace(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return -1
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize))
}

func findRomsFolders() []string {
	if p := os.Getenv("X7_TEST_ROOT"); p != "" {
		return []string{p}
	}
	return nil
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

func openWindow(url string) {}
