package main

import (
	"errors"
	"strings"
	"testing"
)

func TestVerifyWorkerProcess(t *testing.T) {
	t.Parallel()

	t.Run("valid worker passes", func(t *testing.T) {
		t.Parallel()
		info, err := verifyWorkerProcess("ojt-worker", func() ([]procInfo, error) {
			return []procInfo{{
				PID:             4242,
				UID:             10001,
				State:           "S",
				EnvironReadable: true,
				Environ:         []string{"PATH=/usr/bin", "OJT_UNIX_SOCKET=/tmp/ojt.sock"},
			}}, nil
		}, 10001, 0)
		if err != nil {
			t.Fatalf("expected valid worker to pass, got %v", err)
		}
		if info.PID != 4242 {
			t.Fatalf("expected PID 4242, got %d", info.PID)
		}
	})

	t.Run("scan error propagates", func(t *testing.T) {
		t.Parallel()
		_, err := verifyWorkerProcess("chibi-worker", func() ([]procInfo, error) {
			return nil, errors.New("proc unavailable")
		}, 1000, 1000)
		if err == nil || !strings.Contains(err.Error(), "proc unavailable") {
			t.Fatalf("expected scan error, got %v", err)
		}
	})

	t.Run("zero or multiple processes rejected", func(t *testing.T) {
		t.Parallel()
		if _, err := verifyWorkerProcess("voicevox-go", func() ([]procInfo, error) { return nil, nil }, 1000, 1000); err == nil {
			t.Fatal("expected error for 0 worker processes")
		}
		if _, err := verifyWorkerProcess("voicevox-go", func() ([]procInfo, error) {
			return []procInfo{{PID: 1, UID: 1000, State: "S"}, {PID: 2, UID: 1000, State: "S"}}, nil
		}, 1000, 1000); err == nil {
			t.Fatal("expected error for 2 worker processes")
		}
	})

	t.Run("zombie process rejected", func(t *testing.T) {
		t.Parallel()
		_, err := verifyWorkerProcess("ojt-worker", func() ([]procInfo, error) {
			return []procInfo{{PID: 99, UID: 1000, State: "Z"}}, nil
		}, 1000, 1000)
		if err == nil || !strings.Contains(err.Error(), "zombie") {
			t.Fatalf("expected zombie rejection, got %v", err)
		}
	})

	t.Run("UID drop violation rejected", func(t *testing.T) {
		t.Parallel()
		_, err := verifyWorkerProcess("chibi-worker", func() ([]procInfo, error) {
			return []procInfo{{PID: 99, UID: 0, State: "S"}}, nil
		}, 10001, 0)
		if err == nil || !strings.Contains(err.Error(), "UID") {
			t.Fatalf("expected UID mismatch error, got %v", err)
		}
	})

	t.Run("secret env leak rejected", func(t *testing.T) {
		t.Parallel()
		for _, prefix := range forbiddenWorkerEnvPrefixes {
			_, err := verifyWorkerProcess("voicevox-go", func() ([]procInfo, error) {
				return []procInfo{{
					PID:             100,
					UID:             10001,
					State:           "S",
					EnvironReadable: true,
					Environ:         []string{"PATH=/usr/bin", prefix + "secret-val"},
				}}, nil
			}, 10001, 0)
			if err == nil || !strings.Contains(err.Error(), "secret leaked") {
				t.Fatalf("expected secret leak rejection for %s, got %v", prefix, err)
			}
		}
	})
}
