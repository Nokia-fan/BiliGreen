package main

import (
	"strings"
	"testing"
)

func TestSafeName(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"A\nB\tC\rD", "A_B_C_D"},
		{"A\x00B\x1fC", "A_B_C"},
		{"  中文 🎬  ", "中文 🎬"},
		{"/\\:*?\"<>|", "_________"},
		{" \t\n", "bilibili-video"},
		{strings.Repeat("片", 121), strings.Repeat("片", 120)},
	} {
		if got := safeName(tt.input); got != tt.want {
			t.Errorf("safeName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
