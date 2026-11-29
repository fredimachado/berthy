package setup

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestActivationScriptsContainNoDownloaders(t *testing.T) {
	downloader := regexp.MustCompile(`\b(curl|wget)\b`)
	cases := []struct {
		name   string
		staged Staged
		stage  string
	}{
		{"restart", Staged{}, "up"},
		{"failed restart", Staged{}, "recover"},
		{"binary", Staged{Binary: true}, "up"},
		{"config", Staged{Config: true}, "up"},
		{"binary and config", Staged{Binary: true, Config: true}, "up"},
		{"addition", stagedAddition(), "up"},
		{"recovery", Staged{Config: true}, "recover"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &guardRunner{stage: tc.stage}
			err := Activate(context.Background(), r, "127.0.0.1:7710", tc.staged, time.Second)
			if (err != nil) != (tc.stage == "recover") {
				t.Fatalf("activation error: %v", err)
			}
			if r.restarts == 0 {
				t.Error("restart was not sent")
			}
			if tc.staged.Binary || tc.staged.Config {
				if r.input == "" {
					t.Error("guard stdin was empty")
				}
			}
			if tc.stage == "recover" {
				want := "/bin/sh " + guardPath + " no yes now"
				if !tc.staged.Config {
					want = "systemctl stop berthy"
				}
				found := false
				for _, command := range r.calls {
					if strings.HasPrefix(command, want) {
						found = true
					}
				}
				if !found {
					t.Errorf("recovery command %q was not sent", want)
				}
			}
			for i, command := range r.calls {
				if word := downloader.FindString(command); word != "" {
					t.Errorf("command %d contains downloader %q", i, word)
				}
			}
			if word := downloader.FindString(r.input); word != "" {
				t.Errorf("guard stdin contains downloader %q", word)
			}
			if word := downloader.FindString(prepareProbeScript(tc.staged)); word != "" {
				t.Errorf("probe script contains downloader %q", word)
			}
		})
	}
}
