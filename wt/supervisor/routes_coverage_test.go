package main

import (
	"os"
	"strings"
	"testing"
)

// routeInfo is one method and path pattern in any supervisor route table.
type routeInfo struct {
	method, path string
}

// openMethodRoutes lists what each route without a fixed method dispatches to, because the table cannot tell. An empty list marks a route that is documented elsewhere or serves the panel.
var openMethodRoutes = map[string][]string{
	"/admin": {},
	"/admin/{rest...}": {},
	"/apps": {"GET /apps"},
	"/apps/{rest...}": {},
	"/apps/{name}/backups/{rest...}": {
		"GET /apps/{name}/backups",
		"POST /apps/{name}/backups",
		"PUT /apps/{name}/backups/config",
		"POST /apps/{name}/backups/import",
		"GET /apps/{name}/backups/{file}/download",
		"POST /apps/{name}/backups/{file}/restore",
	},
	"/apps/{name}/database/{rest...}": {
		"GET /apps/{name}/database/rows",
		"POST /apps/{name}/database/query",
		"POST /apps/{name}/database/exec",
		"GET /apps/{name}/database/changes",
		"GET /apps/{name}/database/export",
		"POST /apps/{name}/database/import",
		"POST /apps/{name}/database/maintenance",
	},
	"/apps/{name}/deployments/{rest...}": {
		"GET /apps/{name}/deployments/{id}",
		"POST /apps/{name}/deployments/{id}/cancel",
		"GET /apps/{name}/deployments/{id}/logs",
		"GET /apps/{name}/deployments/{id}/logs/stream",
	},
	"/apps/{name}/jobs/{rest...}": {
		"GET /apps/{name}/jobs",
		"POST /apps/{name}/jobs",
		"GET /apps/{name}/jobs/{id}",
		"POST /apps/{name}/jobs/{id}/cancel",
		"POST /apps/{name}/jobs/{id}/retry",
	},
	"/auth/tokens": {"GET /auth/tokens", "POST /auth/tokens"},
	"/auth/tokens/{id}": {"DELETE /auth/tokens/{id}"},
	"/healthz": {"GET /healthz"},
	"/identity/users": {"GET /identity/users", "POST /identity/users"},
	"/identity/users/{rest...}": {
		"GET /identity/users/{id}",
		"PATCH /identity/users/{id}",
		"DELETE /identity/users/{id}",
		"POST /identity/users/{id}/password",
	},
	"/readyz": {"GET /readyz"},
}

func newStorageServerRoutes() *routeTable {
	s := &storageServer{}

	return s.buildStorageRoutes()
}

// normaliseRoutePath replaces every captured segment so OpenAPI templates compare equal.
func normaliseRoutePath(path string) string {
	segments := routeSegments(path)

	for i, segment := range segments {
		if strings.HasPrefix(segment, "{") {
			segments[i] = "{}"
		}
	}

	return "/" + strings.Join(segments, "/")
}

// routeEntries lists every method and path in the route tables, so the OpenAPI coverage check can compare them.
func (s *supervisor) routeEntries(t *testing.T) (entries []routeInfo) {
	t.Helper()

	tables := []*routeTable{
		s.buildAppRoutes(),
		newStorageServerRoutes(),
		s.identityAppRoutes(),
		s.adminRoutes(),
		s.publicRoutes(),
	}

	for _, table := range tables {
		for _, route := range table.routes {
			pattern := "/" + strings.Join(route.pattern, "/")

			if route.method == "" {
				open, ok := openMethodRoutes[pattern]
				if !ok {
					t.Errorf("list the methods behind %s in openMethodRoutes", pattern)
				}

				for _, entry := range open {
					method, path, _ := strings.Cut(entry, " ")
					entries = append(entries, routeInfo{
						method: method,
						path: normaliseRoutePath(path),
					})
				}

				continue
			}

			entries = append(entries, routeInfo{
				method: route.method,
				path: normaliseRoutePath(pattern),
			})
		}
	}

	return
}

// TestOpenAPIDocumentsRoutes fails when a method or path exists in the route tables but not in openapi.yaml.
func TestOpenAPIDocumentsRoutes(t *testing.T) {
	data, err := os.ReadFile("../openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}

	documented := map[string]struct{}{}

	var path string

	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(line, "  /") || strings.HasPrefix(line, "  \"/") {
			raw := strings.Trim(strings.TrimSuffix(trimmed, ":"), "\"")
			path = normaliseRoutePath(raw)

			continue
		}

		switch trimmed {
		case "delete:", "get:", "head:", "options:", "patch:", "post:", "put:":
			if path != "" && strings.HasPrefix(line, "    ") {
				documented[strings.ToUpper(strings.TrimSuffix(trimmed, ":"))+" "+path] = struct{}{}
			}
		}
	}

	for _, entry := range (&supervisor{}).routeEntries(t) {
		key := strings.ToUpper(entry.method) + " " + entry.path

		if _, ok := documented[key]; !ok {
			t.Errorf("openapi.yaml is missing %s", key)
		}
	}
}

// TestOpenAPIDeclaresPathParameters fails when a templated path does not declare one of its parameters.
func TestOpenAPIDeclaresPathParameters(t *testing.T) {
	data, err := os.ReadFile("../openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}

	paths, _, _ := strings.Cut(string(data), "\ncomponents:\n")

	for block := range strings.SplitSeq(paths, "\n  \"/") {
		path, rest, _ := strings.Cut(block, "\":\n")

		for _, segment := range routeSegments(path) {
			name, ok := strings.CutPrefix(segment, "{")
			if !ok {
				continue
			}

			name = strings.TrimSuffix(name, "}")

			if strings.Contains(rest, "- name: "+name+"\n") || name == "name" && strings.Contains(rest, "/parameters/AppName") {
				continue
			}

			t.Errorf("openapi.yaml /%s does not declare the %s parameter", path, name)
		}
	}
}
