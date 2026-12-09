package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"kedgr/internal/api"
	"kedgr/internal/strictjson"
)

const serverUsage = "usage: server list -e ENV [--json]"

// serverMembers are the JSON member names of api.Server, exactly as the agent writes them.
var serverMembers = func() []string {
	t := reflect.TypeFor[api.Server]()
	names := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		names = append(names, api.JSONField[api.Server](t.Field(i).Name))
	}
	return names
}()

// decodeServer decodes one server of the agent's answer, reading only the members whose names match api.Server's exactly:
// encoding/json alone would also take "Name" or "NAME" for "name". The record must be one object, with no key twice, and
// with a non-empty name.
func decodeServer(record json.RawMessage) (api.Server, bool) {
	var members map[string]json.RawMessage
	if strictjson.Unmarshal(record, &members) != nil || members == nil {
		return api.Server{}, false
	}
	exact := make(map[string]json.RawMessage, len(serverMembers))
	for _, name := range serverMembers {
		if value, ok := members[name]; ok {
			exact[name] = value
		}
	}
	data, err := json.Marshal(exact)
	var server api.Server
	if err != nil || json.Unmarshal(data, &server) != nil || server.Name == "" {
		return api.Server{}, false
	}
	return server, true
}

// printServers prints the servers of the agent's cluster as a table, or as indented JSON when asJSON is set. The agent's own
// server shows its role as "manager (agent)". An answer that is not a list of objects, each with a name, prints nothing in
// either format.
func printServers(out, errout io.Writer, body []byte, asJSON bool) int {
	var records []json.RawMessage
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '[' || json.Unmarshal(body, &records) != nil {
		fmt.Fprintln(errout, "invalid agent response")
		return 1
	}
	servers := make([]api.Server, len(records))
	for i, record := range records {
		var ok bool
		if servers[i], ok = decodeServer(record); !ok {
			fmt.Fprintln(errout, "invalid agent response")
			return 1
		}
	}
	if asJSON {
		var pretty bytes.Buffer
		if json.Indent(&pretty, body, "", "  ") != nil {
			fmt.Fprintln(errout, "invalid agent response")
			return 1
		}
		fmt.Fprintln(out, pretty.String())
		return 0
	}
	s := styleFor(out, true)
	var table cliTable
	table.header(s, "Name", "Role", "State", "Availability", "Node", "Address", "Tasks", "Labels")
	for _, server := range servers {
		role := server.Role
		if server.Agent {
			role += " (agent)"
		}
		labels := "-"
		if len(server.Labels) > 0 {
			pairs := make([]string, 0, len(server.Labels))
			for _, key := range slices.Sorted(maps.Keys(server.Labels)) {
				pairs = append(pairs, key+"="+server.Labels[key])
			}
			labels = strings.Join(pairs, ", ")
		}
		table.row(terminalSafe(server.Name), terminalSafe(role), terminalSafe(server.State), terminalSafe(server.Availability),
			terminalSafe(cmp.Or(server.Node, "-")), terminalSafe(server.Address), fmt.Sprint(server.Tasks), terminalSafe(labels))
	}
	if err := table.write(out, s); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	return 0
}
