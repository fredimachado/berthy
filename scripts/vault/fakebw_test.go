package vault

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const fakeDirEnv = "KEDGR_VAULT_FAKE_DIR"

type fakeFailure struct {
	Stderr string `json:"stderr"`
	Code   int    `json:"code"`
}

type fakeState struct {
	Session  string                 `json:"session"`
	Status   string                 `json:"status"`
	Backfill bool                   `json:"backfill"`
	Fail     map[string]fakeFailure `json:"fail"`
	Garbage  map[string]string      `json:"garbage"`
	Corrupt  map[string]bool        `json:"corrupt"`
	Canary   string                 `json:"canary"`
	Folders  []fakeFolder           `json:"folders"`
	Items    []map[string]any       `json:"items"`
	Blobs    map[string][]byte      `json:"blobs"`
	NextID   int                    `json:"next_id"`
}

type fakeFolder struct{ ID, Name string }

type fakeCall struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
}

func fakeBW(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dir := os.Getenv(fakeDirEnv)
	if dir == "" {
		fmt.Fprintln(stderr, "fake bw needs a fixture directory")
		return 99
	}
	call, err := json.Marshal(fakeCall{Tool: "bw", Args: args})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 99
	}
	if err := appendFakeLog(dir, "calls.jsonl", append(call, '\n')); err != nil {
		fmt.Fprintln(stderr, err)
		return 99
	}
	violate := func(message string) {
		if err := appendFakeLog(dir, "violations.txt", []byte(message+"\n")); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	var operands []string
	noninteractive := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--nointeraction":
			noninteractive = true
		case arg == "--session":
			violate("bw called with --session")
			i++ // Discard the supplied session. The fake only uses BW_SESSION.
		case strings.HasPrefix(arg, "--session="):
			violate("bw called with --session")
		default:
			operands = append(operands, arg)
		}
	}
	if !noninteractive {
		violate("bw called without --nointeraction")
	}
	for _, name := range []string{"BW_CLEANEXIT", "BW_RESPONSE", "BW_RAW", "BW_PRETTY", "BW_QUIET"} {
		if _, present := os.LookupEnv(name); present {
			violate("bw inherited " + name)
		}
	}
	var st fakeState
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		violate("bw could not read its fixture state")
		fmt.Fprintln(stderr, err)
		return 99
	}
	if st.Canary != "" {
		for _, entry := range os.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			if strings.Contains(value, st.Canary) {
				violate("bw inherited the canary in " + name)
			}
		}
	}

	if len(operands) != 1 || !slices.Contains([]string{"status", "sync", "encode"}, operands[0]) {
		violate("unsupported bw command")
		return 99
	}
	command := operands[0]
	if failure, found := st.Fail[command]; found {
		return fakeBWFailure(failure, stdout, stderr)
	}
	if garbage, found := st.Garbage[command]; found {
		fmt.Fprint(stdout, garbage)
		return 0
	}
	switch command {
	case "status":
		status := st.Status
		if status == "" {
			status = "locked"
			if os.Getenv("BW_SESSION") == st.Session {
				status = "unlocked"
			}
		}
		data := map[string]string{"serverUrl": "https://vault.invalid", "status": status}
		if err := json.NewEncoder(stdout).Encode(data); err != nil {
			violate("bw could not write status")
			return 99
		}
	case "sync":
		if st.Backfill {
			return fakeBWFailure(fakeFailure{Stderr: "Error: KeyIdBackfillError: API call failed during user key id backfill\n" +
				strings.Repeat("    at KeyIdBackfill.run (bw.js:1:1)\n", 2)}, stdout, stderr)
		}
		fmt.Fprintln(stdout, "Syncing complete.")
	case "encode":
		encoded := base64.NewEncoder(base64.StdEncoding, stdout)
		_, copyErr := io.Copy(encoded, stdin)
		if err := encoded.Close(); copyErr != nil || err != nil {
			violate("bw could not encode stdin")
			return 99
		}
	}
	return 0
}

func fakeBWFailure(failure fakeFailure, stdout, stderr io.Writer) int {
	if os.Getenv("BW_RESPONSE") == "true" {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"success": false, "message": failure.Stderr})
	} else {
		fmt.Fprint(stderr, failure.Stderr)
	}
	if _, present := os.LookupEnv("BW_CLEANEXIT"); present {
		return 0
	}
	if failure.Code == 0 {
		return 1
	}
	return failure.Code
}

func appendFakeLog(dir, name string, data []byte) error {
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// A pipeline can start two fakes. Keep each record in one append.
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
