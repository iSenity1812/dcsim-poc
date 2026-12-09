//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRejectedCandidateDoesNotReplaceRunningConfig(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "collector")
	script := `#!/bin/sh
if [ "$1" = validate ]; then
  case "$(cat "${2#--config=}")" in invalid) exit 1;; esac
  exit 0
fi
case "$(cat "${1#--config=}")" in crash) exit 1;; esac
exec sleep 60
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := &runner{dir: dir, bin: binary, startupWait: 100 * time.Millisecond}
	defer r.close()
	ctx := context.Background()
	if err := r.apply(ctx, []byte("good")); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{"invalid", "crash"} {
		if err := r.apply(ctx, []byte(candidate)); err == nil {
			t.Fatalf("%s config accepted", candidate)
		}
		if r.cmd == nil {
			t.Fatalf("%s candidate stopped the previous collector", candidate)
		}
		active, err := os.ReadFile(filepath.Join(dir, "active.yaml"))
		if err != nil || strings.TrimSpace(string(active)) != "good" {
			t.Fatalf("active config changed: %q %v", active, err)
		}
		if candidate == "crash" {
			backup, err := os.ReadFile(filepath.Join(dir, "last_known_good.yaml"))
			if err != nil || string(backup) != "good" {
				t.Fatalf("last known good config lost: %q %v", backup, err)
			}
		}
	}
}
