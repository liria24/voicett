package speech

import (
	"testing"
)

func TestParseCgroupCPUMax(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw      string
		wantCPUs int
		wantOK   bool
	}{
		{"max 100000\n", 0, false},
		{"200000 100000\n", 2, true},
		{"50000 100000\n", 1, true},
		{"250000 100000", 3, true},
		{"400000 100000", 4, true},
		{"0 100000", 0, false},
		{"200000 0", 0, false},
		{"bad", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseCgroupCPUMax(tc.raw)
		if got != tc.wantCPUs || ok != tc.wantOK {
			t.Errorf("parseCgroupCPUMax(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.wantCPUs, tc.wantOK)
		}
	}

	// Non-positive pids are treated as a safe no-op returning nil.
	if err := lowerChildProcessPriority(0); err != nil {
		t.Fatalf("lowerChildProcessPriority(0) unexpected error: %v", err)
	}
}
