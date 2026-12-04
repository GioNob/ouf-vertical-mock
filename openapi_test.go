package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type openAPIProperty struct {
	Enum  []string
	Const any
}

type openAPISchema struct {
	Ref        string `json:"$ref"`
	Properties map[string]openAPIProperty
}

type openAPIHeader struct {
	Ref      string `json:"$ref"`
	Required bool
}

type openAPIResponse struct {
	Ref     string `json:"$ref"`
	Headers map[string]openAPIHeader
	Content map[string]struct{ Schema openAPISchema }
}

type openAPISecurity []map[string][]string

type openAPIDocument struct {
	Security openAPISecurity
	Paths    map[string]map[string]struct {
		Security  *openAPISecurity
		Responses map[string]openAPIResponse
	}
	Components struct {
		Headers         map[string]openAPIHeader
		Responses       map[string]openAPIResponse
		Schemas         map[string]openAPISchema
		SecuritySchemes map[string]struct{ Type, Scheme string }
	}
}

func TestOpenAPIPublicContract(t *testing.T) {
	raw, err := os.ReadFile("docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec openAPIDocument
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	bearer := spec.Components.SecuritySchemes["readBearer"]
	if bearer.Type != "http" || bearer.Scheme != "bearer" ||
		len(spec.Security) != 1 || len(spec.Security[0]) != 1 {
		t.Fatal("expected read bearer security at document level")
	}
	if scopes, found := spec.Security[0]["readBearer"]; !found || len(scopes) != 0 {
		t.Fatal("expected readBearer without scopes")
	}

	// Inventory of the public dispatch in ServeHTTP and read, with a working
	// request for each path template and a missing-collection case where applicable.
	routes := []struct {
		template, path, unknown string
	}{
		{"/collections", "/collections", ""},
		{"/collections/{c}/schema", "/collections/edicole/schema", "/collections/missing/schema"},
		{"/collections/{c}/items", itemsURL, "/collections/missing/items"},
		{"/health/live", "/health/live", ""},
		{"/health/ready", "/health/ready", ""},
	}
	var paths []string
	for _, route := range routes {
		paths = append(paths, route.template)
	}
	slices.Sort(paths)
	if declared := slices.Sorted(maps.Keys(spec.Paths)); !slices.Equal(declared, paths) {
		t.Fatalf("OpenAPI paths = %v, public paths = %v", declared, paths)
	}

	for _, route := range routes {
		t.Run(route.template, func(t *testing.T) {
			operations := spec.Paths[route.template]
			get, found := operations["get"]
			if !found || len(operations) != 1 {
				t.Fatal("expected exactly a GET operation")
			}
			probe := strings.HasPrefix(route.path, "/health/")
			if probe && (get.Security == nil || len(*get.Security) != 0) || !probe && get.Security != nil {
				t.Fatal("probes must disable security, reads must inherit the bearer")
			}

			l := newLab(t)
			observed := map[string]map[string]bool{}
			check := func(status int, path, body, token string) *httptest.ResponseRecorder {
				t.Helper()
				w := l.request(http.MethodGet, path, body, token, status)
				statusKey := strconv.Itoa(w.Code)
				declared, ok := get.Responses[statusKey]
				if !ok {
					t.Fatalf("%s produced undocumented status %s", path, statusKey)
				}
				if declared.Ref != "" {
					declared = openAPIComponent(t, spec.Components.Responses, "responses", declared.Ref)
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s %s: expected Cache-Control: no-store", path, statusKey)
				}
				for _, name := range []string{"X-Schema-Version", "Retry-After", "WWW-Authenticate"} {
					header, listed := declared.Headers[name]
					if header.Ref != "" {
						header = openAPIComponent(t, spec.Components.Headers, "headers", header.Ref)
					}
					present := w.Header().Get(name) != ""
					if present && !listed || header.Required && !present {
						t.Errorf("%s %s: header %s presence differs from OpenAPI", path, statusKey, name)
					}
				}
				if value := w.Header().Get("Retry-After"); value != "" {
					seconds, err := strconv.Atoi(value)
					if err != nil || seconds < 1 {
						t.Errorf("%s %s: invalid Retry-After %q", path, statusKey, value)
					}
				}

				content, hasJSON := declared.Content["application/json"]
				if hasJSON == probe || len(declared.Content) > 1 {
					t.Fatalf("%s %s: expected JSON for reads and an empty probe response", path, statusKey)
				}
				schema := content.Schema
				codes := schema.Properties["code"].Enum
				if schema.Ref != "" {
					component := openAPIComponent(t, spec.Components.Schemas, "schemas", schema.Ref)
					if len(codes) == 0 {
						codes = component.Properties["code"].Enum
					}
					schema = component
				}
				if observed[statusKey] == nil {
					observed[statusKey] = map[string]bool{}
				}
				if status >= 400 && hasJSON {
					result := decode[map[string]string](t, w)
					code := result["code"]
					if !slices.Contains(codes, code) || code == "" {
						t.Fatalf("%s %s: code %q outside OpenAPI enum %v", path, statusKey, code, codes)
					}
					if status == http.StatusGone {
						if result["sourceCode"] == "" || result["sourceCode"] != schema.Properties["sourceCode"].Const ||
							!slices.Contains(schema.Properties["reason"].Enum, result["reason"]) {
							t.Fatalf("cursor expiration differs from OpenAPI: %v", result)
						}
					}
					observed[statusKey][code] = true
				}
				for _, code := range codes {
					if _, seen := observed[statusKey][code]; !seen {
						observed[statusKey][code] = false
					}
				}
				return w
			}

			if probe {
				check(204, route.path, "", "")
				l.request(http.MethodHead, route.path, "", "", 405)
				if route.path == "/health/ready" {
					l.failed = errors.New("journal unavailable")
					check(503, route.path, "", "")
				}
			} else {
				check(200, route.path, "", "reader")
				check(401, route.path, "", "")
				check(400, route.path, strings.Repeat("x", (32<<10)+1), "reader")
				if route.unknown != "" {
					check(404, route.unknown, "", "reader")
				}
				w := l.request(http.MethodPost, route.path, "", "reader", 405)
				if code := decode[map[string]string](t, w)["code"]; code != "METHOD_NOT_ALLOWED" {
					t.Fatalf("unsupported method produced code %q", code)
				}

				l.command("outage", `{"kind":"RATE_LIMITED","duration":"PT1S"}`)
				check(429, route.path, "", "reader")
				l.clock = l.clock.Add(time.Second)
				l.command("outage", `{"kind":"UNAVAILABLE","duration":"PT1S","retryAfter":2}`)
				check(503, route.path, "", "reader")
				l.clock = l.clock.Add(time.Second)
				l.command("outage", `{"kind":"UNAVAILABLE","duration":"PT1S"}`)
				check(503, route.path, "", "reader")
				l.clock = l.clock.Add(time.Second)
			}
			if route.path == itemsURL {
				check(400, route.path+"?limit=0", "", "reader")
				check(400, route.path+"?mode=other", "", "reader")
				check(400, "/collections/cantieri/items?mode=CURSOR", "", "reader")
				check(400, route.path+"?fields=missing", "", "reader")
				check(400, route.path+"?cursor=invalid", "", "reader")

				token := *l.page(route.path).Next
				l.command("reset", "{}")
				w := check(410, route.path+"?cursor="+token, "", "reader")
				if reason := decode[map[string]string](t, w)["reason"]; reason != "EPOCH_CHANGED" {
					t.Fatalf("expired epoch produced reason %q", reason)
				}
				l.inject("edicole", "create", "fittizia")
				since := l.clock.Format(time.RFC3339)
				l.clock = l.clock.Add(l.cfg.Retention + time.Second)
				w = check(410, route.path+"?mode=WATERMARK&changedSince="+since, "", "reader")
				if reason := decode[map[string]string](t, w)["reason"]; reason != "RETENTION" {
					t.Fatalf("expired history produced reason %q", reason)
				}

				// The unread arrival is serializable, but its expiry is in
				// year 10000 and cannot be serialized as RFC 3339.
				l.clock = time.Date(9999, 12, 31, 12, 0, 0, 0, time.UTC)
				l.inject("edicole", "create", "fittizia-a")
				l.inject("edicole", "create", "fittizia-b")
				check(500, route.path+"?limit=1", "", "reader")
			}

			for status := range get.Responses {
				codes, seen := observed[status]
				if !seen {
					t.Errorf("OpenAPI status %s has no observed response", status)
				}
				for code, seen := range codes {
					if !seen {
						t.Errorf("OpenAPI status %s code %s has no observed response", status, code)
					}
				}
			}
		})
	}
}

func openAPIComponent[T any](t *testing.T, components map[string]T, kind, ref string) T {
	t.Helper()
	name, local := strings.CutPrefix(ref, "#/components/"+kind+"/")
	component, found := components[name]
	if !local || !found {
		t.Fatalf("invalid OpenAPI %s reference %q", kind, ref)
	}
	return component
}
