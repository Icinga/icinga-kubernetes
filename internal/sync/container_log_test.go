package sync

import "testing"

func TestTruncateLine(t *testing.T) {
	tests := []struct {
		name string
		line string
		n    int
		want string
	}{
		{"ascii", "abcdef", 3, "abc"},
		{"cut at rune start", "ab€cd", 2, "ab"},
		{"cut inside rune", "ab€cd", 3, "ab"},
		{"cut at rune end", "ab€cd", 5, "ab€"},
		{"keeps invalid bytes before cut", "a\xffb€c", 4, "a\xffb"},
		{"backs off at most UTFMax-1 bytes", "a\x80\x80\x80\x80\x80b", 5, "a\x80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncateLine(tt.line, tt.n); got != tt.want {
				t.Errorf("truncateLine(%q, %d) = %q, want %q", tt.line, tt.n, got, tt.want)
			}
		})
	}
}
