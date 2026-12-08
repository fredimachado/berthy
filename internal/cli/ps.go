package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"kedgr/internal/api"
)

func printPS(out, errout io.Writer, body []byte, asJSON, all bool) int {
	var records []json.RawMessage
	if len(bytes.TrimSpace(body)) == 0 || bytes.TrimSpace(body)[0] != '[' || json.Unmarshal(body, &records) != nil {
		fmt.Fprintln(errout, "invalid agent response")
		return 1
	}
	apps := make([]api.App, len(records))
	for i, record := range records {
		if len(bytes.TrimSpace(record)) == 0 || bytes.TrimSpace(record)[0] != '{' || json.Unmarshal(record, &apps[i]) != nil || !apps[i].Ref.Complete() {
			fmt.Fprintln(errout, "invalid agent response")
			return 1
		}
	}
	indices, _ := api.InventoryRows(apps, all)
	if asJSON {
		selected := make([]json.RawMessage, 0, len(indices))
		for _, i := range indices {
			selected = append(selected, records[i])
		}
		data, err := json.MarshalIndent(selected, "", "  ")
		if err != nil {
			fmt.Fprintln(errout, "invalid agent response")
			return 1
		}
		fmt.Fprintln(out, string(data))
		return 0
	}
	// The Servers column appears only when the shown replicas run on more than one server.
	shownServers := map[string]bool{}
	for _, i := range indices {
		for _, role := range apps[i].Roles {
			for _, replica := range role.Replicas {
				if replica.Server != "" {
					shownServers[replica.Server] = true
				}
			}
		}
	}
	withServers := len(shownServers) > 1
	s := styleFor(out, true)
	var table cliTable
	header := []string{"App", "Kind", "Roles", "Docker name", "Replicas", "Health", "Running image", "Backup age"}
	if withServers {
		header = slices.Insert(header, 5, "Servers")
	}
	table.header(s, header...)
	for _, i := range indices {
		a := apps[i]
		var roles, counts, servers, health, images, backups []string
		for _, role := range a.Roles {
			roles = append(roles, role.Name)
			desired := "?"
			if role.Desired != nil {
				desired = fmt.Sprint(*role.Desired)
			}
			counts = append(counts, fmt.Sprintf("%d/%s", role.Running, desired))
			for _, replica := range role.Replicas {
				if replica.Server != "" && !slices.Contains(servers, replica.Server) {
					servers = append(servers, replica.Server)
				}
				status := replica.Health
				if replica.State != "" && replica.State != "running" {
					status = replica.State
				}
				if status != "" && !slices.Contains(health, status) {
					health = append(health, status)
				}
				if replica.State == "running" && replica.Image != "" && !slices.Contains(images, replica.Image) {
					images = append(images, replica.Image)
				}
			}
		}
		for _, backup := range a.Backups {
			age := backup.Age
			if age == "" {
				age = "-"
			}
			backups = append(backups, backup.Name+": "+age)
		}
		cell := func(values []string) string {
			if len(values) == 0 {
				return "-"
			}
			return terminalSafe(strings.Join(values, ", "))
		}
		row := []string{terminalSafe(a.DisplayName()), terminalSafe(a.Ref.Kind), cell(roles), terminalSafe(a.DisplayDockerName()), cell(counts), cell(health), cell(images), cell(backups)}
		if withServers {
			slices.Sort(servers)
			row = slices.Insert(row, 5, cell(servers))
		}
		table.row(row...)
	}
	if err := table.write(out, s); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	return 0
}
