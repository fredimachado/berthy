// Package setuptest provides setup probe fixtures for tests.
package setuptest

import "sort"

type ProbeFacts map[string][]string

func NewProbeFacts(network string) ProbeFacts {
	return ProbeFacts{
		"os": {"Linux"}, "arch": {"x86_64"}, "systemd": {"yes"}, "addr": {"172.31.250.10/24"},
		"curl": {"/usr/bin/curl"}, "wget": {""}, "docker": {"/usr/bin/docker"},
		"docker_version": {"29.9.3"}, "docker_client_version": {"29.9.3"}, "docker_active": {"active"}, "docker_enabled": {"enabled"},
		"swarm": {"active true"}, "network": {`overlay swarm true ` + network + ` [{"Subnet":"10.253.0.0/24"}]`},
		"ingress_subnets": {`[{"Subnet":"10.254.0.0/24"}]`}, "ingress_error": {""}, "network_error": {""},
		"bin_sha": {""}, "user": {""}, "user_groups": {""}, "unit_sha": {""}, "service_active": {""},
		"service_enabled": {""}, "data_dir_stat": {""}, "agent_config": {""}, "agent_config_stat": {""},
	}
}

func (p ProbeFacts) Lines() []string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines []string
	for _, k := range keys {
		for _, v := range p[k] {
			lines = append(lines, k+"="+v)
		}
	}
	return lines
}
