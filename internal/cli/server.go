package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"kedgr/internal/api"
)

const serverUsage = "usage: server list -e ENV [--json]"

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
		record = bytes.TrimSpace(record)
		if len(record) == 0 || record[0] != '{' || json.Unmarshal(record, &servers[i]) != nil || servers[i].Name == "" {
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
	table.header(s, "Name", "Role", "State", "Availability", "Address", "Tasks", "Labels")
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
			terminalSafe(server.Address), fmt.Sprint(server.Tasks), terminalSafe(labels))
	}
	if err := table.write(out, s); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	return 0
}
