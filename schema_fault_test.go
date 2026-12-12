package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// A client timeout while the mock is writing its reply, after the window commit.
type lostSchemaReply struct{ *httptest.ResponseRecorder }

func (w lostSchemaReply) Write([]byte) (int, error) { return 0, context.DeadlineExceeded }

func TestSchemaCursorRecovery(t *testing.T) {
	for _, profile := range []string{"disabled", "v5-active"} {
		t.Run(profile, func(t *testing.T) {
			l := schemaLab(t, "sportelli", profile)
			l.inject("sportelli", "create", "a")
			const items = "/collections/sportelli/items"
			cursor := l.page(items + "?mode=SNAPSHOT&fields=id").Resume.Cursor
			l.inject("sportelli", "update", "a")
			path := items + "?fields=id&limit=1&cursor=" + cursor
			// An interrupted append before the transaction newline is not a commit.
			f, err := os.OpenFile(l.path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteString("{\"window\":"); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
			l.restart()
			if len(l.Windows) != 0 {
				t.Fatal("uncommitted window")
			}
			req := httptest.NewRequest("GET", path, nil)
			req.Header.Set("Authorization", "Bearer reader")
			dropped := lostSchemaReply{httptest.NewRecorder()}
			l.ServeHTTP(dropped, req)
			if dropped.Code != 200 || dropped.Body.Len() != 0 || len(l.Windows) != 1 {
				t.Fatal("expected timeout after commit")
			}
			l.restart()
			l.inject("sportelli", "update", "a")
			first := l.request("GET", path, "", "reader", 200).Body.String()
			l.restart()
			if first != l.request("GET", path, "", "reader", 200).Body.String() || len(l.Windows) != 1 {
				t.Fatal("duplicate window or changed reply")
			}
			for _, bad := range []string{strings.Replace(path, "limit=1", "limit=2", 1), strings.Replace(path, "fields=id", "fields=nome", 1), path + "&extra=x"} {
				l.request("GET", bad, "", "reader", 400)
			}
			var e envelope
			if err := json.Unmarshal([]byte(first), &e); err != nil || len(e.Items) != 1 || e.Items[0].Revision != 2 || e.Next == nil || len(l.Windows) != 1 {
				t.Fatal("wrong committed cut")
			}
			next := "items?fields=id&cursor=" + *e.Next
			client := schemaClient{lab: l, name: "sportelli"}
			l.command("outage", `{"collection":"sportelli","kind":"RATE_LIMITED","duration":"PT1S"}`)
			client.get(next, 429)
			client.revoked = true
			l.clock = l.now().Add(2 * time.Second)
			l.cfg.ReadToken = sha256.Sum256([]byte("rotated"))
			l.restart()
			if client.get(next, 200) != nil || client.reads != 1 {
				t.Fatal("read after revocation")
			}
			// Independent direct negative probe with the expired credential.
			l.request("GET", "/collections/sportelli/"+next, "", "reader", 401)
			if len(l.Windows) != 1 || len(l.lastRead) != 0 {
				t.Fatal("unauthorized progress")
			}
		})
	}
}

// Only a simulated consumer owns practice selection. No negotiation on the
// public read endpoint and no new authority carried in query parameters.
func TestSchemaMixedConsumer(t *testing.T) {
	type policy struct {
		Source, Version, Row, Mapping, Outcome string
		New                                    bool
	}
	c := schemaClient{lab: schemaLab(t, "sportelli", "disabled"), name: "sportelli"}
	approved := policy{c.name, c.version(c.name), "ouf.row-model.v2", "ouf.mapping-bundle.v1", "ouf.lot-outcome.v1", true}
	var pin string
	accept := func(p policy) bool {
		if p != approved {
			return false
		}
		resp := decode[object](t, c.get("schema", 200))
		projection, ok := resp["projection"].(object)
		if !ok || resp["collection"] != p.Source || resp["schemaVersion"] != p.Version {
			return false
		}
		doc, err := resolveFixture(projection["document"].(object))
		if err != nil {
			return false
		}
		projection["document"] = doc
		observed := digest(object{"schemaVersion": p.Version, "projection": projection})
		if pin == "" {
			pin = observed
		}
		return observed == pin
	}
	if accept(approved) {
		t.Fatal("silent downgrade")
	}
	switchSchemaProfile(c.lab, "v5")
	if !accept(approved) {
		t.Fatal("missing projection")
	}
	for _, key := range []string{"Source", "Version", "Row", "Mapping", "Outcome", "New", "unknown"} {
		raw, _ := json.Marshal(approved)
		var values object
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}
		values[key] = "v1"
		if key == "New" {
			values[key] = false
		}
		bad, _ := json.Marshal(values)
		var p policy
		if strictJSON(bad, &p) == nil && accept(p) {
			t.Fatal(key)
		}
	}
	switchSchemaProfile(c.lab, "v5-description")
	if accept(approved) {
		t.Fatal("description drift under same native pin")
	}
	if c.reads != 0 || c.runs != 0 || len(c.Windows) != 0 {
		t.Fatal("side effect")
	}
}

func TestSchemaProfileOpenAPI(t *testing.T) {
	patch := schemaJSON(t, "docs/schema-profile.patch.json")
	paths := patch["paths"].(object)
	responses := patch["components"].(object)["responses"].(object)
	c := schemaClient{lab: schemaLab(t, "recapiti", "v5"), name: "recapiti"}
	check := func(path string, status int) {
		body := decode[object](t, c.get(path, status))
		operation := paths["/collections/{c}/"+path].(object)["get"].(object)
		ref := operation["responses"].(object)[fmt.Sprint(status)].(object)["$ref"].(string)
		r := responses[strings.TrimPrefix(ref, "#/components/responses/")].(object)
		spec := r["content"].(object)["application/json"].(object)["schema"].(object)
		code := spec["properties"].(object)["code"].(object)["enum"].([]any)[0]
		if code != body["code"] {
			t.Fatal(code)
		}
	}
	check("items", 403)
	c.command("schema", `{"collection":"recapiti","action":"remove","name":"nome"}`)
	check("schema", 409)
	check("items", 409)
}
