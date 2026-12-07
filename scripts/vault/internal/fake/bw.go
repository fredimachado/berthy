// Package fake implements the CLI fixtures used by the vault script tests.
package fake

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const DirEnv = "KEDGR_VAULT_FAKE_DIR"

type Failure struct {
	Stderr string `json:"stderr"`
	Code   int    `json:"code"`
}

type State struct {
	Session             string             `json:"session"`
	Status              string             `json:"status"`
	Backfill            bool               `json:"backfill"`
	Fail                map[string]Failure `json:"fail"`
	Garbage             map[string]string  `json:"garbage"`
	Corrupt             map[string]bool    `json:"corrupt"`
	Canary              string             `json:"canary"`
	Folders             []Folder           `json:"folders"`
	Items               []map[string]any   `json:"items"`
	Blobs               map[string][]byte  `json:"blobs"`
	NextID              int                `json:"next_id"`
	RemoveLocalFile     string             `json:"remove_local_file,omitempty"`
	LeaveReadOnlyFolder bool               `json:"leave_read_only_folder,omitempty"`
	NullVirtualFolderID bool               `json:"null_virtual_folder_id,omitempty"`
	EditKeeps           bool               `json:"edit_keeps,omitempty"` // edit item answers with the stored item unchanged
	Kedgr               Kedgr              `json:"kedgr"`
	RealJQ              string             `json:"real_jq,omitempty"` // the jq the fake jq runs
}

const ReadOnlyWorkFolder = "held"

type Folder struct{ ID, Name string }

type Call struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
}

// Run dispatches the fake based on the executable name.
func Run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch strings.TrimSuffix(filepath.Base(argv[0]), ".exe") {
	case "bw":
		return runBW(argv[1:], stdin, stdout, stderr)
	case "kedgr":
		return runKedgr(argv[1:], stdin, stdout, stderr)
	case "jq":
		return runJQ(argv[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "unsupported fake command")
		return 99
	}
}

type fixture struct {
	dir     string
	st      State
	violate func(string)
}

// openFixture logs the call, reads the shared state and applies the canary rule.
// bw, kedgr and jq all log to calls.jsonl.
func openFixture(tool string, args []string, stderr io.Writer) (*fixture, bool) {
	dir := os.Getenv(DirEnv)
	if dir == "" {
		fmt.Fprintln(stderr, "fake "+tool+" needs a fixture directory")
		return nil, false
	}
	call, err := json.Marshal(Call{Tool: tool, Args: args})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false
	}
	if err := appendFakeLog(dir, "calls.jsonl", append(call, '\n')); err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false
	}
	fx := &fixture{dir: dir, violate: func(message string) {
		if err := appendFakeLog(dir, "violations.txt", []byte(message+"\n")); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}}
	data, err := os.ReadFile(fx.statePath())
	if err == nil {
		err = json.Unmarshal(data, &fx.st)
	}
	if err != nil {
		fx.violate(tool + " could not read its fixture state")
		fmt.Fprintln(stderr, err)
		return nil, false
	}
	if fx.st.Canary != "" {
		fx.checkEnvironment(tool, "the canary", fx.st.Canary)
	}
	return fx, true
}

func (fx *fixture) statePath() string { return filepath.Join(fx.dir, "state.json") }

// checkEnvironment records a violation for each environment value that contains text.
func (fx *fixture) checkEnvironment(tool, what, text string) {
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.Contains(value, text) {
			fx.violate(tool + " inherited " + what + " in " + name)
		}
	}
}

func runBW(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fx, ok := openFixture("bw", args, stderr)
	if !ok {
		return 99
	}
	st, violate := &fx.st, fx.violate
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

	command := strings.Join(operands[:min(2, len(operands))], " ")
	if !slices.Contains([]string{"status", "sync", "encode", "list folders", "list items", "create folder",
		"create item", "edit item", "create attachment", "get attachment"}, command) {
		violate("unsupported bw command")
		return 99
	}
	status := st.Status
	if status == "" {
		status = "locked"
		if os.Getenv("BW_SESSION") == st.Session {
			status = "unlocked"
		}
	}
	if len(operands) >= 2 && status != "unlocked" {
		return fakeBWFailure(Failure{Stderr: "Vault is locked."}, stdout, stderr)
	}
	if failure, found := st.Fail[command]; found {
		return fakeBWFailure(failure, stdout, stderr)
	}
	if garbage, found := st.Garbage[command]; found {
		fmt.Fprint(stdout, garbage)
		return 0
	}
	switch command {
	case "status":
		data := map[string]string{"serverUrl": "https://vault.invalid", "status": status}
		if err := json.NewEncoder(stdout).Encode(data); err != nil {
			violate("bw could not write status")
			return 99
		}
	case "sync":
		if st.Backfill {
			return fakeBWFailure(Failure{Stderr: "Error: KeyIdBackfillError: API call failed during user key id backfill\n" +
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
	default:
		if err := fakeVaultCommand(fx, command, operands[2:], stdin, stdout); err != nil {
			violate(err.Error())
			return 99
		}
	}
	return 0
}

func fakeVaultCommand(fx *fixture, command string, args []string, stdin io.Reader, stdout io.Writer) error {
	st, statePath, violate := &fx.st, fx.statePath(), fx.violate
	respond := json.NewEncoder(stdout).Encode
	switch command {
	case "list folders", "list items":
		archived := command == "list items" && len(args) == 3 && args[2] == "--archived"
		if archived {
			args = args[:2]
		}
		var search string
		if len(args) == 2 && args[0] == "--search" {
			search = strings.ToLower(args[1])
		} else if command != "list folders" || len(args) != 0 {
			return fmt.Errorf("%s needs --search", command)
		}
		if garbage, found := st.Garbage["list items --archived"]; archived && found {
			_, err := fmt.Fprint(stdout, garbage)
			return err
		}
		matches := func(name string) bool {
			return strings.Contains(strings.ToLower(name), search)
		}
		found := []map[string]any{}
		if command == "list folders" {
			var virtualID any = ""
			if st.NullVirtualFolderID {
				virtualID = nil
			}
			found = append(found, map[string]any{"id": virtualID, "name": "No Folder"})
			for _, folder := range st.Folders {
				if matches(folder.Name) {
					found = append(found, map[string]any{"id": folder.ID, "name": folder.Name})
				}
			}
		} else {
			for _, item := range st.Items {
				name, _ := item["name"].(string)
				isArchived, _ := item["archived"].(bool)
				if isArchived == archived && matches(name) {
					found = append(found, withoutNulls(item))
				}
			}
		}
		return respond(found)
	case "create folder", "create item", "edit item":
		if command == "edit item" && len(args) != 1 || command != "edit item" && len(args) != 0 {
			return fmt.Errorf("%s has the wrong arguments", command)
		}
		var payload map[string]any
		data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, stdin))
		if err != nil || json.Unmarshal(data, &payload) != nil || payload == nil {
			return fmt.Errorf("%s needs base64-encoded JSON object", command)
		}
		if command != "create folder" {
			checkItemRequest(fx, command, payload)
		}
		if command == "edit item" {
			return editItem(st, statePath, args[0], payload, respond)
		}
		st.NextID++
		if command == "create folder" {
			name, ok := payload["name"].(string)
			if !ok {
				return fmt.Errorf("create folder needs a name")
			}
			id := fmt.Sprintf("folder-%d", st.NextID)
			st.Folders = append(st.Folders, Folder{ID: id, Name: name})
			payload = map[string]any{"id": id, "name": name}
		} else {
			if len(payload) != len(itemKeys) {
				violate("create item needs exactly the 12 request keys")
			}
			payload["id"] = fmt.Sprintf("item-%d", st.NextID)
			st.Items = append(st.Items, payload)
		}
		if err := st.write(statePath); err != nil {
			return err
		}
		return respond(withoutNulls(payload))
	case "create attachment":
		if len(args) != 4 || args[0] != "--file" || args[2] != "--itemid" {
			return fmt.Errorf("create attachment needs --file and --itemid")
		}
		item := st.item(args[3])
		if item == nil {
			return fmt.Errorf("cannot attach to missing item")
		}
		data, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		st.NextID++
		id := fmt.Sprintf("att-%d", st.NextID)
		size := strconv.Itoa(len(data) + 65)
		attachments, _ := item["attachments"].([]any)
		item["attachments"] = append(attachments, map[string]any{
			"id": id, "fileName": filepath.Base(args[1]), "size": size, "sizeName": size + " Bytes",
			"url": "https://vault.invalid/attachments/" + id,
		})
		if st.Blobs == nil {
			st.Blobs = make(map[string][]byte)
		}
		st.Blobs[id] = data
		if err := st.write(statePath); err != nil {
			return err
		}
		return respond(withoutNulls(item))
	case "get attachment":
		if len(args) != 5 || args[1] != "--itemid" || args[3] != "--output" {
			return fmt.Errorf("get attachment needs an ID, --itemid and --output")
		}
		out := args[4]
		if filepath.Base(out) == out {
			violate("get attachment output needs a path separator")
		}
		item := st.item(args[2])
		attachments, _ := item["attachments"].([]any)
		for _, entry := range attachments {
			att, _ := entry.(map[string]any)
			if att["id"] != args[0] {
				continue
			}
			data, ok := st.Blobs[args[0]]
			if !ok {
				break
			}
			name, _ := att["fileName"].(string)
			if st.Corrupt[name] && len(data) > 0 {
				data[0] ^= 1
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(out, data, 0o600); err != nil {
				return err
			}
			if st.RemoveLocalFile != "" {
				if err := os.Remove(st.RemoveLocalFile); err != nil {
					return err
				}
			}
			if st.LeaveReadOnlyFolder {
				dir := filepath.Join(filepath.Dir(out), ReadOnlyWorkFolder)
				if err := os.Mkdir(dir, 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(dir, "fixture"), nil, 0o600); err != nil {
					return err
				}
				if err := os.Chmod(dir, 0o500); err != nil {
					return err
				}
			}
			fmt.Fprintln(stdout, "Saved "+out)
			return nil
		}
		return fmt.Errorf("attachment missing from fixture")
	}
	return fmt.Errorf("unsupported vault command")
}

var itemKeys = []string{"organizationId", "folderId", "type", "name", "notes", "favorite",
	"fields", "login", "secureNote", "card", "identity", "reprompt"}

// checkItemRequest applies the rules every create item and edit item request follows: all 12 keys are present, and
// no child process sees a field value in its environment.
func checkItemRequest(fx *fixture, command string, payload map[string]any) {
	if slices.ContainsFunc(itemKeys, func(key string) bool {
		_, present := payload[key]
		return !present
	}) {
		fx.violate(command + " needs all 12 request keys")
	}
	fields, _ := payload["fields"].([]any)
	for _, entry := range fields {
		field, _ := entry.(map[string]any)
		if value, _ := field["value"].(string); value != "" {
			fx.checkEnvironment("bw", "a field value", value)
		}
	}
}

// editItem replaces a stored item as bw edit item does. Attachments are not part of an edit, so the stored ones stay.
func editItem(st *State, statePath, id string, payload map[string]any, respond func(any) error) error {
	for i, item := range st.Items {
		if item["id"] != id {
			continue
		}
		if st.EditKeeps {
			return respond(withoutNulls(item))
		}
		payload["id"] = id
		delete(payload, "attachments")
		if attachments, found := item["attachments"]; found {
			payload["attachments"] = attachments
		}
		st.Items[i] = payload
		if err := st.write(statePath); err != nil {
			return err
		}
		return respond(withoutNulls(payload))
	}
	return fmt.Errorf("edit item needs an existing item")
}

func withoutNulls(item map[string]any) map[string]any {
	output := maps.Clone(item)
	maps.DeleteFunc(output, func(_ string, value any) bool { return value == nil })
	return output
}

func (st *State) write(path string) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func (st *State) item(id string) map[string]any {
	for _, item := range st.Items {
		if item["id"] == id {
			return item
		}
	}
	return nil
}

func fakeBWFailure(failure Failure, stdout, stderr io.Writer) int {
	if os.Getenv("BW_RESPONSE") == "true" {
		//nolint:errcheck // The configured fake failure still determines the exit code if writing fails.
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
