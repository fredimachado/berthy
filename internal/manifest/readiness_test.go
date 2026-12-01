package manifest

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestReadinessFormsAndBudget(t *testing.T) {
	for _, tc := range []struct{ name, role, timeout, field, message string }{
		{name: "minimal", role: "port: 8080\n        readiness: {path: /healthz}"},
		{name: "every setting", role: "port: 8080\n        readiness: {path: '/healthz?full=1', status: 204, timeout: 10s}"},
		{name: "implicit budget allows 120s", role: "port: 8080\n        readiness: {path: /h, timeout: 120s}"},
		{"implicit budget refuses 121s", "port: 8080\n        readiness: {path: /h, timeout: 121s}", "", ".timeout", "readiness timeout must be from 1s to deploy_timeout"},
		{"above the app's budget", "port: 8080\n        readiness: {path: /h, timeout: 11s}", "10s", ".timeout", "readiness timeout must be from 1s to deploy_timeout"},
		{"below 1s", "port: 8080\n        readiness: {path: /h, timeout: 999ms}", "", ".timeout", "readiness timeout must be from 1s to deploy_timeout"},
		{"not a duration", "port: 8080\n        readiness: {path: /h, timeout: soon}", "", ".timeout", "readiness timeout must be from 1s to deploy_timeout"},
		{"no port", "readiness: {path: /h}", "", "", "readiness needs port"},
		{"port zero", "port: 0\n        readiness: {path: /h}", "", "", "readiness needs port"},
		{"no path", "port: 8080\n        readiness: {status: 200}", "", ".path", "readiness path must start with / and use URL characters"},
		{"relative path", "port: 8080\n        readiness: {path: healthz}", "", ".path", "readiness path must start with / and use URL characters"},
		{"space in path", "port: 8080\n        readiness: {path: '/a b'}", "", ".path", "readiness path must start with / and use URL characters"},
		{"status below 100", "port: 8080\n        readiness: {path: /h, status: 99}", "", ".status", "readiness status must be from 100 to 599"},
		{"status above 599", "port: 8080\n        readiness: {path: /h, status: 600}", "", ".status", "readiness status must be from 100 to 599"},
		{"unknown field", "port: 8080\n        readiness: {path: /h, body: ok}", "", ".body", "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadWorkerHealth(t, "        "+tc.role, tc.timeout)
			if tc.message != "" {
				requireHealthProblem(t, err, workerPath+".readiness"+tc.field, tc.message)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("compose app", func(t *testing.T) {
		_, err := Load(writeFiles(t, map[string]string{
			"berthy.yml": "project: demo\nnetwork: demo\napps:\n  api:\n    kind: compose\n    file: api.yml\n" +
				"    roles:\n      worker:\n        port: 8080\n        readiness: {path: /h}\n",
			"api.yml": "services: {}\n",
		}), "prod")
		requireHealthProblem(t, err, workerPath+".readiness", "readiness is for image apps")
	})
}

func TestReadinessIsCheckedForUptimeRoles(t *testing.T) {
	_, err := loadWorkerHealth(t, "        health: {uptime: 20s}\n        readiness: {path: /h}", "")
	requireHealthProblem(t, err, workerPath+".readiness", "readiness needs port")
}

func TestReadinessPolicyResolvesTheEffectiveTimeout(t *testing.T) {
	status := 204
	for _, tc := range []struct {
		name      string
		readiness *Readiness
		budget    string
		want      *ReadinessPolicy
	}{
		{name: "no readiness"},
		{"default budget", &Readiness{Path: "/h"}, "", &ReadinessPolicy{Path: "/h", Status: 200, Timeout: 30 * time.Second}},
		{"budget shorter than the default", &Readiness{Path: "/h"}, "10s", &ReadinessPolicy{Path: "/h", Status: 200, Timeout: 10 * time.Second}},
		{"explicit values", &Readiness{Path: "/h", Status: &status, Timeout: "5s"}, "10s", &ReadinessPolicy{Path: "/h", Status: 204, Timeout: 5 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := App{Kind: "image", Deploy: Deploy{DeployTimeout: tc.budget}, Roles: map[string]Role{"web": {Port: 8080, Readiness: tc.readiness}}}
			got, err := app.ReadinessPolicy("web")
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("got %+v, want no policy", *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Fatalf("got %+v, want %+v", got, *tc.want)
			}
		})
	}
}

func TestReadinessAddsNoTimeoutProblemToABadDeployTimeout(t *testing.T) {
	_, err := loadWorkerHealth(t, "        port: 8080\n        readiness: {path: /h, timeout: 500ms}", "soon")
	var problems Problems
	if !errors.As(err, &problems) {
		t.Fatalf("got %v, want problems", err)
	}
	var paths []string
	for _, p := range problems {
		paths = append(paths, p.Path)
	}
	if want := []string{"apps.api.deploy.deploy_timeout"}; !slices.Equal(paths, want) {
		t.Fatalf("problems at %q, want only %q", paths, want)
	}
}
