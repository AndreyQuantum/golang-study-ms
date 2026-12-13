// Программа ДЗ 1: печатает имя пользователя из переменной окружения, аргументы командной строки и версию Go.
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
)

// userName возвращает имя пользователя из переменной окружения: USER (Linux, macOS) или USERNAME (Windows).
// Если заданы обе, приоритет у USER; если ни одна не задана, возвращается "unknown".
func userName(getenv func(string) string) string {
	for _, key := range []string{"USER", "USERNAME"} {
		if v := getenv(key); v != "" {
			return v
		}
	}
	return "unknown"
}

// run печатает отчет в w. args - аргументы командной строки без имени программы.
func run(w io.Writer, getenv func(string) string, args []string, goVersion string) {
	fmt.Fprintf(w, "user: %s\n", userName(getenv))
	fmt.Fprintf(w, "args: %d\n", len(args))
	for i, a := range args {
		fmt.Fprintf(w, "  [%d] %s\n", i, a)
	}
	fmt.Fprintf(w, "go: %s\n", goVersion)
}

func main() {
	run(os.Stdout, os.Getenv, os.Args[1:], runtime.Version())
}
