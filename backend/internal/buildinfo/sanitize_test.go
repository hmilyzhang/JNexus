package buildinfo

import (
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"2.112":   "2.112", // valid (current milestone series)
		"1.130":   "1.130", // valid (pre-2.0 scheme)
		"2.":      "",      // broken value exported on a machine without git
		"2":       "",      // missing fractional part
		"":        "",
		" 2.111 ": "2.111",
		"2.abc":   "",
	}
	for in, want := range cases {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestComputeFallbacks(t *testing.T) {
	// A broken env value must not leak into the version: the fallback is the
	// commit counter of the current series (2.<n>), or 2.0 where git is absent.
	t.Setenv("JNEXUS_VERSION", "2.")
	major, minor, ok := strings.Cut(compute(), ".")
	if !ok || major != "2" || minor == "" {
		t.Errorf("compute() with broken env = %q, want a valid 2.<n> fallback", major+"."+minor)
	}
	t.Setenv("JNEXUS_VERSION", "2.55")
	if got := compute(); got != "2.55" {
		t.Errorf("compute() with valid env = %q, want 2.55", got)
	}
}
