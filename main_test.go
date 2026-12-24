package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestRenderTemplateReplacesContainerFields(t *testing.T) {
	tmpl, err := parseTemplate("body", `{"message":"The container {{ container.name }} has the status {{ container.status }} at {{ time.rfc3339 }}"}`)
	if err != nil {
		t.Fatalf("parseTemplate() error = %v", err)
	}

	rendered, err := renderTemplate(tmpl, map[string]any{
		"container": map[string]any{
			"name":   "api",
			"status": "unhealthy",
		},
		"time": map[string]any{
			"rfc3339": "2026-03-20T17:21:00Z",
		},
	})
	if err != nil {
		t.Fatalf("renderTemplate() error = %v", err)
	}

	wantParts := []string{`api`, `unhealthy`, `2026-03-20T17:21:00Z`}
	for _, want := range wantParts {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered template %q does not contain %q", rendered, want)
		}
	}
}

func TestRenderTemplateReplacesEventFields(t *testing.T) {
	tmpl, err := parseTemplate("body", `{"event":"{{ event.type }}","transition":"{{ event.previous_state }} -> {{ event.current_state }}"}`)
	if err != nil {
		t.Fatalf("parseTemplate() error = %v", err)
	}

	rendered, err := renderTemplate(tmpl, map[string]any{
		"event": map[string]any{
			"type":           "running_state_change",
			"previous_state": "running",
			"current_state":  "exited",
		},
	})
	if err != nil {
		t.Fatalf("renderTemplate() error = %v", err)
	}

	wantParts := []string{`running_state_change`, `running -> exited`}
	for _, want := range wantParts {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered template %q does not contain %q", rendered, want)
		}
	}
}

func TestIsUnhealthyContainer(t *testing.T) {
	t.Run("unhealthy", func(t *testing.T) {
		if !isUnhealthyContainer(containerDetails{Health: "unhealthy"}) {
			t.Fatal("expected unhealthy container to be detected")
		}
	})

	t.Run("healthy", func(t *testing.T) {
		if isUnhealthyContainer(containerDetails{Health: "healthy"}) {
			t.Fatal("expected healthy container to be ignored")
		}
	})

	t.Run("missing health state", func(t *testing.T) {
		if isUnhealthyContainer(containerDetails{}) {
			t.Fatal("expected container without health status to be ignored")
		}
	})
}

func TestIsRunningStateChange(t *testing.T) {
	t.Run("running to exited", func(t *testing.T) {
		if !isRunningStateChange(containerDetails{State: "running"}, containerDetails{State: "exited"}) {
			t.Fatal("expected running to exited to be detected")
		}
	})

	t.Run("running to running", func(t *testing.T) {
		if isRunningStateChange(containerDetails{State: "running"}, containerDetails{State: "running"}) {
			t.Fatal("expected running to running to be ignored")
		}
	})

	t.Run("exited to dead", func(t *testing.T) {
		if isRunningStateChange(containerDetails{State: "exited"}, containerDetails{State: "dead"}) {
			t.Fatal("expected non-running transition to be ignored")
		}
	})

	t.Run("missing previous state", func(t *testing.T) {
		if isRunningStateChange(containerDetails{}, containerDetails{State: "exited"}) {
			t.Fatal("expected missing previous state to be ignored")
		}
	})
}

func TestParseNamePatterns(t *testing.T) {
	got, err := parseNamePatterns(" api, /db ,,myapp-*, ")
	if err != nil {
		t.Fatalf("parseNamePatterns() error = %v", err)
	}
	if want := []string{"api", "db", "myapp-*"}; !slices.Equal(got, want) {
		t.Fatalf("parseNamePatterns() = %q, want %q", got, want)
	}
}

func TestLoadConfigContainerFilter(t *testing.T) {
	setEnv := func(t *testing.T, include, exclude string) {
		t.Setenv("REQUEST_URL", "https://example.invalid")
		t.Setenv("REQUEST_BODY_TEMPLATE", "{}")
		t.Setenv("INCLUDE_CONTAINERS", include)
		t.Setenv("EXCLUDE_CONTAINERS", exclude)
	}

	t.Run("reads both variables", func(t *testing.T) {
		setEnv(t, "myapp-*", "myapp-worker")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatalf("loadConfig() error = %v", err)
		}
		if !slices.Equal(cfg.filter.include, []string{"myapp-*"}) || !slices.Equal(cfg.filter.exclude, []string{"myapp-worker"}) {
			t.Fatalf("unexpected filter: %+v", cfg.filter)
		}
	})

	t.Run("rejects invalid include pattern", func(t *testing.T) {
		setEnv(t, "api[", "")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "INCLUDE_CONTAINERS") {
			t.Fatalf("expected INCLUDE_CONTAINERS error, got %v", err)
		}
	})

	t.Run("rejects invalid exclude pattern", func(t *testing.T) {
		setEnv(t, "", "api[")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "EXCLUDE_CONTAINERS") {
			t.Fatalf("expected EXCLUDE_CONTAINERS error, got %v", err)
		}
	})
}

func TestContainerFilterAllows(t *testing.T) {
	tests := []struct {
		name      string
		filter    containerFilter
		container string
		want      bool
	}{
		{"no filter", containerFilter{}, "api", true},
		{"included", containerFilter{include: []string{"api"}}, "api", true},
		{"not included", containerFilter{include: []string{"api"}}, "db", false},
		{"no partial match", containerFilter{include: []string{"api"}}, "api-2", false},
		{"included by wildcard", containerFilter{include: []string{"myapp-*"}}, "myapp-web-1", true},
		{"excluded", containerFilter{exclude: []string{"db"}}, "db", false},
		{"not excluded", containerFilter{exclude: []string{"db"}}, "api", true},
		{"excluded by wildcard", containerFilter{exclude: []string{"*-test"}}, "api-test", false},
		{"exclude wins", containerFilter{include: []string{"myapp-*"}, exclude: []string{"myapp-worker"}}, "myapp-worker", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.filter.allows(tt.container); got != tt.want {
				t.Fatalf("allows(%q) = %t, want %t", tt.container, got, tt.want)
			}
		})
	}
}

func TestContainerSummaryNameSkipsLinkAliases(t *testing.T) {
	summary := dockerContainerSummary{Names: []string{"/web/database", "/db"}}
	if got := summary.name(); got != "db" {
		t.Fatalf("name() = %q, want %q", got, "db")
	}
}

func TestCheckAppliesContainerFilter(t *testing.T) {
	names := []string{"myapp-web", "myapp-worker", "other"}
	state := "running"
	var inspected []string

	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/json" {
			var list []map[string]any
			for _, name := range names {
				list = append(list, map[string]any{"Id": name, "Names": []string{"/" + name}})
			}
			json.NewEncoder(w).Encode(list)
			return
		}

		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")
		inspected = append(inspected, name)
		json.NewEncoder(w).Encode(map[string]any{
			"Id":   name,
			"Name": "/" + name,
			"State": map[string]any{
				"Status": state,
				"Health": map[string]any{"Status": "unhealthy"},
			},
		})
	}))
	defer docker.Close()

	var notifications []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		notifications = append(notifications, string(body))
	}))
	defer target.Close()

	t.Setenv("REQUEST_URL", target.URL)
	t.Setenv("REQUEST_BODY_TEMPLATE", "{{ event.type }} {{ container.name }}")
	t.Setenv("NOTIFY_ON_RUNNING_STATE_CHANGE", "true")
	t.Setenv("INCLUDE_CONTAINERS", "myapp-*")
	t.Setenv("EXCLUDE_CONTAINERS", "myapp-worker")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}

	m := &monitor{
		docker:   &dockerClient{baseURL: docker.URL, httpClient: docker.Client()},
		http:     target.Client(),
		cfg:      cfg,
		notified: make(map[string]containerDetails),
		lastSeen: make(map[string]containerDetails),
	}

	for _, state = range []string{"running", "exited"} {
		if err := m.check(context.Background()); err != nil {
			t.Fatalf("check() error = %v", err)
		}
	}

	if want := []string{"unhealthy myapp-web", "running_state_change myapp-web"}; !slices.Equal(notifications, want) {
		t.Fatalf("notifications = %q, want %q", notifications, want)
	}
	if want := []string{"myapp-web", "myapp-web"}; !slices.Equal(inspected, want) {
		t.Fatalf("inspected = %q, want %q", inspected, want)
	}
}
