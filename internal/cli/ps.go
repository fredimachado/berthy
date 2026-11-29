package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"berthy/internal/api"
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
	s := styleFor(out, true)
	var table cliTable
	table.header(s, "App", "Kind", "Roles", "Docker name", "Replicas", "Health", "Running image", "Backup age")
	for _, i := range indices {
		a := apps[i]
		var roles, counts, health, images, backups []string
		for _, role := range a.Roles {
			roles = append(roles, role.Name)
			desired := "?"
			if role.Desired != nil {
				desired = fmt.Sprint(*role.Desired)
			}
			counts = append(counts, fmt.Sprintf("%d/%s", role.Running, desired))
			for _, replica := range role.Replicas {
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
		table.row(terminalSafe(a.DisplayName()), terminalSafe(a.Ref.Kind), cell(roles), terminalSafe(a.DisplayDockerName()), cell(counts), cell(health), cell(images), cell(backups))
	}
	if err := table.write(out, s); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	return 0
}
