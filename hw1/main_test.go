package main

import (
	"bytes"
	"testing"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestUserName(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"USER", map[string]string{"USER": "alice"}, "alice"},
		{"USERNAME на Windows", map[string]string{"USERNAME": "bob"}, "bob"},
		{"USER приоритетнее USERNAME", map[string]string{"USER": "alice", "USERNAME": "bob"}, "alice"},
		{"не задано", map[string]string{}, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := userName(envOf(tt.env)); got != tt.want {
				t.Errorf("userName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"без аргументов", nil, "user: alice\nargs: 0\ngo: go1.26\n"},
		{"с аргументами", []string{"-v", "файл.txt"}, "user: alice\nargs: 2\n  [0] -v\n  [1] файл.txt\ngo: go1.26\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			run(&buf, envOf(map[string]string{"USER": "alice"}), tt.args, "go1.26")
			if got := buf.String(); got != tt.want {
				t.Errorf("run() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}
