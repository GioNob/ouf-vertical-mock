package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func schemaLab(t *testing.T, name, profile string) *lab {
	t.Helper()
	l := &lab{T: t, clock: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	cfg := config{Dir: t.TempDir(), DomainFile: filepath.Join("examples", "domain-v5-"+name+".json"),
		Seed: 73, Cycle: time.Minute, Retention: 7 * 24 * time.Hour, MaxLate: 10 * time.Minute,
		ReadToken: sha256.Sum256([]byte("reader")), AdminToken: sha256.Sum256([]byte("admin"))}
	var err error
	cfg.SchemaFixture, err = loadSchemaFixture(cfg, profile)
	if err != nil {
		d, _ := loadDomain(cfg.DomainFile, cfg.MaxLate)
		t.Fatalf("%v (%s)", err, digest(d))
	}
	l.store, err = openStore(cfg, func() time.Time { return l.clock })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.lock.Close() })
	return l
}

func switchSchemaProfile(l *lab, profile string) {
	l.Helper()
	f, err := loadSchemaFixture(l.cfg, profile)
	if err != nil {
		l.Fatal(err)
	}
	l.cfg.SchemaFixture = f
	l.restart()
}

func TestSchemaV5Profiles(t *testing.T) {
	l := schemaLab(t, "sportelli", "disabled")
	const path = "/collections/sportelli/schema"
	// Fixed public epoch only for byte-for-byte response vectors. No cursor is generated.
	l.Epoch = strings.Repeat("a", 32)
	v1 := l.request("GET", path, "", "reader", 200).Body.Bytes()
	if bytes.Contains(v1, []byte("projection")) {
		t.Fatal("projection on v1")
	}
	for _, p := range []string{"v5", "v5-description", "disabled"} {
		switchSchemaProfile(l, p)
		l.Epoch = strings.Repeat("a", 32)
		l.request("GET", path, "", "admin", 401)
		l.request("GET", path, "", "", 401)
		b := l.request("GET", path, "", "reader", 200).Body.Bytes()
		if p == "disabled" {
			if !bytes.Equal(b, v1) {
				t.Fatal("v1 changed")
			}
			continue
		}
		var body object
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "projection")
		raw, _ := json.Marshal(body)
		if !bytes.Equal(raw, v1) {
			t.Fatal("native response changed")
		}
		file := filepath.Join("examples", "schema-"+p+".json")
		if os.Getenv("OUF_TEST_UPDATE_VECTORS") == "1" {
			if err := os.WriteFile(file, b, 0644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(want, b) {
			t.Fatalf("wire mismatch %s: %v", file, err)
		}
		l.request("GET", "/collections/sportelli/items", "", "reader", 403)
	}
	for _, p := range []string{"", "V5", "v4", "enabled"} {
		if _, err := loadSchemaFixture(l.cfg, p); err == nil {
			t.Fatal(p)
		}
	}
	c := l.cfg
	c.DomainFile = "examples/domain-lab.json"
	if _, err := loadSchemaFixture(c, "v5"); err == nil {
		t.Fatal("unknown fixture")
	}
	raw, err := os.ReadFile(l.cfg.DomainFile)
	if err != nil {
		t.Fatal(err)
	}
	c.DomainFile = filepath.Join(t.TempDir(), "changed.json")
	for _, changed := range []string{strings.Replace(string(raw), "Voce", "Altro", 1), strings.Replace(string(raw), `"schema":`, `"extra":1,"schema":`, 1)} {
		if err := os.WriteFile(c.DomainFile, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadSchemaFixture(c, "v5"); err == nil {
			t.Fatal("modified fixture")
		}
	}
	l.cfg.DomainFile = "examples/domain-v5-recapiti.json"
	switchSchemaProfile(l, "v5")
	l.request("GET", path, "", "reader", 409)
}

// Count actual requests at the client boundary, including failed attempts.
type schemaClient struct {
	*lab
	name        string
	reads, runs int
	revoked     bool
}

func (c *schemaClient) get(path string, status int) *httptest.ResponseRecorder {
	c.Helper()
	if c.revoked {
		return nil
	}
	if strings.HasPrefix(path, "items") {
		c.reads++
	}
	return c.request(http.MethodGet, "/collections/"+c.name+"/"+path, "", "reader", status)
}

func (c *schemaClient) activate() string {
	c.Helper()
	switchSchemaProfile(c.lab, "v5-active")
	c.runs++
	p := decode[envelope](c.T, c.get("items?mode=SNAPSHOT&fields=id,tipo&limit=1", 200))
	if len(p.Items) != 1 || !p.HasMore || p.Next == nil {
		c.Fatal("missing snapshot page")
	}
	first := p.Items[0]
	p = decode[envelope](c.T, c.get("items?mode=SNAPSHOT&fields=id,tipo&page="+*p.Next, 200))
	if len(p.Items) != 1 || p.Items[0].ID == first.ID || p.HasMore || p.Resume == nil || p.Resume.Cursor == "" {
		c.Fatal("snapshot cut")
	}
	for _, it := range []item{first, p.Items[0]} {
		if len(it.Properties) != 2 || it.Properties["id"] != it.ID || it.Properties["tipo"] == nil {
			c.Fatal("INCLUDE")
		}
	}
	return p.Resume.Cursor
}

func TestSchemaV5Pair(t *testing.T) {
	run := func() []item {
		a := &schemaClient{lab: schemaLab(t, "sportelli", "v5"), name: "sportelli"}
		b := &schemaClient{lab: schemaLab(t, "recapiti", "v5"), name: "recapiti"}
		for _, c := range []*schemaClient{a, b} {
			c.inject(c.name, "create", "synthetic-1")
			c.inject(c.name, "create", "synthetic-2")
			one := c.get("schema", 200).Body.Bytes()
			c.restart()
			two := c.get("schema", 200).Body.Bytes()
			if !bytes.Equal(one, two) || bytes.Contains(one, []byte("synthetic-")) || bytes.Contains(one, []byte("generator")) || c.reads != 0 || c.runs != 0 || len(c.Windows) != 0 {
				t.Fatal("SCHEMA side effect or disclosure")
			}
		}
		ca, cb := a.activate(), b.activate()
		const resume = "items?fields=id,tipo&cursor="
		a.inject(a.name, "update", "synthetic-1")
		a.inject(a.name, "delete", "synthetic-2")
		edit := a.command("schema", `{"collection":"sportelli","action":"describe","name":"nome","description":"Cambiata"}`)
		if edit.SchemaVersion == edit.PreviousSchemaVersion {
			t.Fatal("drift not visible")
		}
		a.get("schema", 409)
		a.get(resume+ca, 409)
		if len(a.Windows) != 0 {
			t.Fatal("drift consumed cursor")
		}
		b.inject(b.name, "update", "synthetic-1")
		other := decode[envelope](t, b.get(resume+cb, 200))
		if len(other.Items) != 1 || other.Items[0].Revision != 2 || other.Next == nil {
			t.Fatal("second source blocked")
		}
		a.command("schema", fmt.Sprintf(`{"collection":"sportelli","action":"revert","version":%q}`, edit.PreviousSchemaVersion))
		switchSchemaProfile(a.lab, "v5")
		if a.get("schema", 200).Header().Get("X-Schema-Version") != edit.PreviousSchemaVersion {
			t.Fatal("pin")
		}
		switchSchemaProfile(a.lab, "v5-active")
		a.command("outage", `{"collection":"sportelli","kind":"RATE_LIMITED","duration":"PT2S"}`)
		if a.get(resume+ca, 429).Header().Get("Retry-After") != "2" || len(a.Windows) != 0 {
			t.Fatal("retry")
		}
		a.clock = a.now().Add(2 * time.Second)
		delta := decode[envelope](t, a.get(resume+ca, 200))
		if len(delta.Items) != 2 || delta.Items[0].ID != "synthetic-1" || delta.Items[0].Revision != 2 || delta.Items[1].ID != "synthetic-2" || delta.Items[1].Op != "DELETE" || delta.Items[1].Properties != nil || delta.Next == nil {
			t.Fatal("delta gap or tombstone")
		}
		a.inject(a.name, "update", "synthetic-1")
		a.restart()
		more := decode[envelope](t, a.get(resume+*delta.Next, 200))
		if len(more.Items) != 1 || more.Items[0].Revision != 3 || a.runs != 1 || b.runs != 1 {
			t.Fatal("non-contiguous")
		}
		return append(append(delta.Items, other.Items...), more.Items...)
	}
	if !reflect.DeepEqual(run(), run()) {
		t.Fatal("non-reproducible pair")
	}
}
