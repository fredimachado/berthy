package manifest

import (
	"testing"
	"time"
)

func TestTimeoutFallbacksFollowDefaults(t *testing.T) {
	command, err := time.ParseDuration(defaultCommandTimeout)
	if err != nil {
		t.Fatal(err)
	}
	job, err := time.ParseDuration(defaultJobTimeout)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]time.Duration{
		"hook":      (Hook{}).TimeoutDuration(),
		"migration": (Migrations{}).TimeoutDuration(),
	} {
		if got != command {
			t.Errorf("%s fallback = %v, want %v", name, got, command)
		}
	}
	for name, got := range map[string]time.Duration{
		"job":    (Job{}).TimeoutDuration(),
		"backup": (Backup{}).TimeoutDuration(),
	} {
		if got != job {
			t.Errorf("%s fallback = %v, want %v", name, got, job)
		}
	}
}
