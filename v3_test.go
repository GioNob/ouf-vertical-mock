package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The same public probe runs against the in-process HTTP server and a
// supplier URL. Fixture provisioning is the only replaceable part.
type v3Suite struct {
	base           *url.URL
	client         *http.Client
	bearer         string
	fixture        func(*testing.T, string, object)
	exactRevisions bool
}

type v3Collection struct {
	Collection, Epoch, SchemaVersion, FieldsSha256 string
	DefaultMode, Deletions, Retention, MaxLateness string
	DeltaModes                                     []string
	RetainedFrom                                   *time.Time
}

type v3Schema struct {
	Epoch, SchemaVersion, FieldsSha256 string
}

type v3Item struct {
	ID, Op, ChangedAt string
	Revision          int64
	Properties        map[string]json.RawMessage
}

func (it v3Item) hash() string {
	body := object{
		"id": it.ID, "revision": strconv.FormatInt(it.Revision, 10),
		"op": it.Op, "changedAt": it.ChangedAt,
	}
	if it.Properties != nil {
		body["properties"] = it.Properties
	}
	return digest(body)
}

type v3Page struct {
	Epoch, Mode, Collection, SchemaVersion, FieldsSha256 string
	Items                                                []v3Item
	Next, SnapshotID                                     *string
	HasMore                                              bool
	SnapshotAt                                           time.Time
	SnapshotComplete                                     *bool
	Resume                                               *resume
}

func v3Require(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func v3JSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var decoded T
	v3Require(t, json.Unmarshal(body, &decoded) == nil, "invalid JSON response")
	return decoded
}

func (s v3Suite) request(t *testing.T, method, path, bearer string, q url.Values, payload object) (int, []byte) {
	t.Helper()
	u := s.base.JoinPath(path)
	u.RawQuery = q.Encode()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		v3Require(t, err == nil, "invalid fixture payload")
		body = bytes.NewReader(raw)
	}
	for attempt := range 3 {
		req, err := http.NewRequest(method, u.String(), body)
		v3Require(t, err == nil, "invalid request for %s", path)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := s.client.Do(req)
		v3Require(t, err == nil, "%s %s: HTTP request failed (%T)", method, path, err)
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		v3Require(t, readErr == nil, "%s %s: truncated HTTP response", method, path)
		if method == http.MethodGet && attempt < 2 && (resp.StatusCode == 429 || resp.StatusCode == 503) {
			if delay := v3RetryAfter(resp.Header.Get("Retry-After")); delay <= 30*time.Second {
				time.Sleep(delay)
				continue
			}
		}
		return resp.StatusCode, data
	}
	panic("unreachable HTTP retry")
}

func v3RetryAfter(value string) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Duration(n) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(time.Until(date), 0)
	}
	return time.Second
}

func (s v3Suite) catalog(t *testing.T) []v3Collection {
	t.Helper()
	status, b := s.request(t, http.MethodGet, "collections", s.bearer, nil, nil)
	v3Require(t, status == http.StatusOK, "GET /collections: HTTP %d", status)
	out := v3JSON[struct {
		Epoch, SchemaVersion string
		Collections          []v3Collection
	}](t, b)
	v3Require(t, out.SchemaVersion != "" && len(out.Collections) > 0, "catalog lacks schemaVersion or collections")
	for i := range out.Collections {
		c := &out.Collections[i]
		if c.Epoch == "" {
			c.Epoch = out.Epoch
		}
		v3Require(t, c.Epoch != "" && c.Collection != "" && c.SchemaVersion != "" &&
			slices.Contains(c.DeltaModes, c.DefaultMode), "invalid catalog entry for %q", c.Collection)
		v3Require(t, c.Deletions == "EXPLICIT" || c.Deletions == "SNAPSHOT_ABSENCE", "unknown deletions mode")
		late, lateErr := duration(c.MaxLateness)
		keep, keepErr := duration(c.Retention)
		v3Require(t, keepErr == nil && keep > 0, "invalid retention for %q", c.Collection)
		if slices.Contains(c.DeltaModes, "WATERMARK") {
			v3Require(t, lateErr == nil && late < keep, "invalid maxLateness for %q", c.Collection)
		}
	}
	return out.Collections
}

func (s v3Suite) collection(t *testing.T, name string) v3Collection {
	t.Helper()
	for _, c := range s.catalog(t) {
		if c.Collection == name {
			return c
		}
	}
	t.Fatalf("collection %q disappeared from the catalog", name)
	return v3Collection{}
}

func v3Path(collection, resource string) string {
	return "collections/" + url.PathEscape(collection) + "/" + resource
}

func (s v3Suite) schema(t *testing.T, c v3Collection) v3Schema {
	t.Helper()
	status, body := s.request(t, http.MethodGet, v3Path(c.Collection, "schema"), s.bearer, nil, nil)
	v3Require(t, status == http.StatusOK, "GET /schema: HTTP %d", status)
	sc := v3JSON[v3Schema](t, body)
	v3Require(t, sc.Epoch == c.Epoch && sc.SchemaVersion != "" && sc.FieldsSha256 != "", "invalid schema envelope")
	return sc
}

func (s v3Suite) page(t *testing.T, c v3Collection, mode string, q url.Values) v3Page {
	t.Helper()
	status, b := s.request(t, http.MethodGet, v3Path(c.Collection, "items"), s.bearer, q, nil)
	v3Require(t, status == http.StatusOK, "GET /items (%s): HTTP %d", mode, status)
	p := v3JSON[v3Page](t, b)
	v3Require(t, p.Mode == mode && p.Collection == c.Collection && p.Epoch == c.Epoch && p.SchemaVersion != "" && p.Items != nil,
		"invalid %s items envelope", mode)
	if p.FieldsSha256 == "" {
		sc := s.schema(t, c)
		v3Require(t, sc.SchemaVersion == p.SchemaVersion, "schema fallback differs from the page version")
		p.FieldsSha256 = sc.FieldsSha256
	}
	for _, it := range p.Items {
		at, err := time.Parse(time.RFC3339Nano, it.ChangedAt)
		v3Require(t, it.ID != "" && it.Revision >= 1 && err == nil && !at.IsZero(), "invalid item identity, revision or changedAt")
		v3Require(t, (it.Op == "UPSERT" && it.Properties != nil) || (it.Op == "DELETE" && it.Properties == nil),
			"invalid item operation or properties")
	}
	return p
}

func (s v3Suite) do(t *testing.T, operation, collection string, args object) {
	t.Helper()
	if args == nil {
		args = object{}
	}
	if collection != "" {
		args["collection"] = collection
	}
	s.fixture(t, operation, args)
}

func TestV3Mock(t *testing.T) {
	_, s := newV3MockSuite(t)
	s.exactRevisions = true
	s.run(t, true, "")
}

func TestV3EventRulesWithZeroLateness(t *testing.T) {
	const collection = "edicole"
	_, s := newV3MockSuite(t)
	s.do(t, "rate", collection, object{"late": 0, "maxLateness": "PT0S"})
	s.eventRules(t, s.collection(t, collection))
}

func TestV3R11CompleteSnapshotWithOlderRevisionOverHTTP(t *testing.T) {
	const collection, id = "cantieri", "v3-stale-presence"
	lab, s := newV3MockSuite(t)
	c := s.collection(t, collection)
	s.inject(t, c, "create", id, nil)
	lab.Lock()
	older := lab.Collections[collection].live[id]
	lab.Unlock()

	s.inject(t, c, "update", id, nil)
	active := s.snapshotPage(t, c, "")
	current := onlyV3Item(t, active, id, 0, "UPSERT")
	v3Require(t, current.Revision > older.Revision, "fixture did not advance the revision")
	m := newV3Oracle()
	m.snapshot(t, []v3Page{active}, 1, map[string]string{id: "APPLIED"})
	s.inject(t, c, "hide", id, nil)
	absent := s.snapshotPage(t, c, "")
	m.snapshot(t, []v3Page{absent}, 2, map[string]string{id: "RETIRED"})
	retired, effects := m.state(c.Epoch, id), len(m.effects)

	// Simulate a stale source projection for a new snapshot in the same epoch.
	s.advance(t, "PT1S")
	lab.Lock()
	lab.Collections[collection].live[id] = older
	lab.Unlock()
	stale := s.snapshotPage(t, c, "")
	onlyV3Item(t, stale, id, older.Revision, "UPSERT")
	v3Require(t, stale.SnapshotAt.After(absent.SnapshotAt), "expected a new snapshot after the absence")
	got := m.stageSnapshot(t, stale, 3, map[string]string{id: "SUPERSEDED"})
	v3Require(t, got == "COMPLETE" && m.generation == 3 && retired.retiredBy == "ABSENCE" &&
		retired.revision == current.Revision && m.state(c.Epoch, id) == retired && len(m.effects) == effects,
		"completed snapshot with an older revision changed the retired object or produced an effect")
}

func newV3MockSuite(t *testing.T) (*lab, v3Suite) {
	t.Helper()
	lab := newLabWithFixtures(t, true)
	reader, admin := rand.Text(), rand.Text()
	lab.cfg.ReadToken = sha256.Sum256([]byte(reader))
	lab.cfg.AdminToken = sha256.Sum256([]byte(admin))
	server := httptest.NewServer(lab)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	v3Require(t, err == nil, "test server URL is invalid")
	s := v3Suite{base: base, bearer: reader, client: server.Client()}
	s.fixture = func(t *testing.T, operation string, args object) {
		t.Helper()
		post := func(operation string, args object) {
			status, _ := s.request(t, http.MethodPost, "admin/"+operation, admin, nil, args)
			v3Require(t, status == http.StatusOK, "mock fixture %s %v: HTTP %d", operation, args, status)
		}
		if operation == "provenance" {
			collection := args["collection"]
			post("schema", object{"collection": collection, "action": "remove", "name": "servizi"})
			post("schema", object{"collection": collection, "action": "add", "name": "SOURCE_URL", "type": "string"})
			post("schema", object{"collection": collection, "action": "add", "name": "CONSULTED_ON", "type": "date"})
			return
		}
		if operation == "prepare" || operation == "reset" {
			args = nil
			operation = "reset"
		}
		post(operation, args)
	}
	return lab, s
}

func TestV3WatermarkWithChangedAtRevisionAndShortLateness(t *testing.T) {
	const collection = "edicole"
	for _, maxLateness := range []string{"PT0.25S", "PT0S"} {
		t.Run(maxLateness, func(t *testing.T) {
			lab, s := newV3MockSuite(t)
			s.do(t, "rate", collection, object{"late": 0, "maxLateness": maxLateness})
			fixture := s.fixture
			s.fixture = func(t *testing.T, operation string, args object) {
				t.Helper()
				kind, _ := args["kind"].(string)
				if operation == "inject" && (kind == "create" || kind == "late" || kind == "update") {
					v3Require(t, args["revision"] == nil, "probe requested an explicit source revision")
					fixture(t, "clock", object{"advance": "PT0.000001S"})
					lab.Lock()
					args["revision"] = lab.now().UnixMicro()
					lab.Unlock()
				}
				fixture(t, operation, args)
			}
			s.watermarkRules(t, s.collection(t, collection))
		})
	}
}

func TestV3Endpoint(t *testing.T) {
	raw := os.Getenv("OUF_CONFORMANCE_URL")
	if raw == "" {
		t.Skip("OUF_CONFORMANCE_URL is unset")
	}
	base, err := url.Parse(raw)
	v3Require(t, err == nil && base.Host != "" && (base.Scheme == "http" || base.Scheme == "https") &&
		base.User == nil && base.RawQuery == "" && base.Fragment == "", "OUF_CONFORMANCE_URL must be a clean HTTP(S) base URL")
	s := v3Suite{base: base, client: &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	if path := os.Getenv("OUF_CONFORMANCE_TOKEN_FILE"); path != "" {
		b, err := os.ReadFile(path)
		v3Require(t, err == nil, "cannot read OUF_CONFORMANCE_TOKEN_FILE")
		s.bearer = strings.TrimSpace(string(b))
		v3Require(t, s.bearer != "", "empty read token file")
	}
	if driver := os.Getenv("OUF_CONFORMANCE_DRIVER"); driver != "" {
		s.fixture = func(t *testing.T, operation string, args object) {
			t.Helper()
			request, err := json.Marshal(object{"operation": operation, "arguments": args})
			v3Require(t, err == nil, "cannot encode fixture request")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, driver)
			cmd.Stdin = bytes.NewReader(append(request, '\n'))
			err = cmd.Run()
			var exit *exec.ExitError
			if operation == "prepare" && errors.As(err, &exit) && exit.ExitCode() == 77 {
				t.Skip("fixture driver does not provide this scenario")
			}
			v3Require(t, err == nil, "fixture driver failed for %s", operation)
		}
	}
	s.run(t, false, os.Getenv("OUF_CONFORMANCE_COLLECTION"))
}
