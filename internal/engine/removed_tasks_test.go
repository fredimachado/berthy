package engine

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestRemovedServiceTasksStreamsCompleteArray(t *testing.T) {
	old := `{"ID":"old","ServiceID":"svc-old","DesiredState":"remove","Status":{"State":"assigned"}}`
	foreign := `{"ID":"foreign","ServiceID":"svc-old-suffix","Spec":{"ContainerSpec":{"Image":"` + strings.Repeat("x", 1<<20) + `"}},"Status":{"State":"running"}}`
	large := "[" + strings.Repeat(foreign+",", 9) + old + "]"
	if len(large) <= maxDockerResponse {
		t.Fatal("fixture must exceed the bounded JSON response limit")
	}
	for _, tc := range []struct {
		name, body string
		invalid    bool
	}{
		{"large unrelated history", large, false},
		{"cut after matching task", "[" + old, true},
		{"cut after comma", "[" + old + ",", true},
		{"non-array", old, true},
		{"null", "null", true},
		{"trailing value", "[" + old + "]{}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := fakeEngine(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path != "/v1.44/tasks" || r.URL.RawQuery != "" {
						t.Errorf("removed task request: %s", r.URL)
					}
					return response(200, tc.body), nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				tasks, err := e.RemovedServiceTasks(ctx, "svc-old")
				if tc.invalid {
					if err == nil || err.Error() != "invalid Docker response" || len(tasks) != 0 {
						t.Fatalf("incomplete/invalid list accepted: tasks=%v error=%v", tasks, err)
					}
					return
				}
				if err != nil || len(tasks) != 1 || tasks[0].ID != "old" || tasks[0].State != "assigned" {
					t.Fatalf("large removed-task list: tasks=%v error=%v", tasks, err)
				}
			})
		})
	}
}
