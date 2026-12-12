package main

// Compiled unchanged with both the baseline production sources and the candidate.
// Only use interfaces already present in the baseline.
import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var returnDir = flag.String("schema-return-dir", "", "isolated journal for D-080")
var returnStage = flag.String("schema-return-stage", "", "prepare, candidate, or return")

func TestSchemaReturn(t *testing.T) {
	if *returnDir == "" {
		t.Skip("use docs/check_return.py")
	}
	stage := *returnStage
	for _, name := range []string{"sportelli", "recapiti"} {
		dir := filepath.Join(*returnDir, name)
		set := func(k, v string) { t.Setenv("OUF_MOCK_"+k, v) }
		set("DATA_DIR", dir)
		set("DOMAIN_FILE", filepath.Join(*returnDir, "domain-v5-"+name+".json"))
		set("SEED", "73")
		set("PORT", "21345")
		set("CLOCK_CONTROL", "disabled")
		set("V3_FIXTURES", "disabled")
		set("READ_MIN_INTERVAL", "PT0S")
		set("RETENTION", "P7D")
		set("MAX_LATENESS", "PT10M")
		set("CYCLE", "PT1M")
		if stage == "candidate" {
			set("SCHEMA_PROFILE", "v5-active")
		} else if stage != "prepare" && stage != "return" {
			t.Fatal(stage)
		}
		for _, role := range []string{"READ", "ADMIN"} {
			path := filepath.Join(t.TempDir(), role)
			if err := os.WriteFile(path, []byte(role), 0600); err != nil {
				t.Fatal(err)
			}
			set(role+"_TOKEN_FILE", path)
		}
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		s, err := openStore(cfg, func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) })
		if err != nil {
			t.Fatal(err)
		}
		base := "/collections/" + name
		call := func(method, path, data, token string) []byte {
			r := httptest.NewRequest(method, path, bytes.NewReader([]byte(data)))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatal(stage, w.Code)
			}
			return w.Body.Bytes()
		}
		get := func(path string) []byte { return call("GET", base+path, "", "READ") }
		save := func(file string, b []byte) {
			if err := os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		read := func(file string) []byte {
			b, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		write := func(kind string) {
			call("POST", "/admin/inject", `{"collection":"`+name+`","id":"fixture","kind":"`+kind+`"}`, "ADMIN")
		}
		page := func(raw []byte, rev int64) envelope {
			var e envelope
			if err := json.Unmarshal(raw, &e); err != nil || len(e.Items) != 1 || e.Items[0].Revision != rev || e.Items[0].ID != "fixture" {
				t.Fatal(stage, rev, err)
			}
			return e
		}
		schemaBody := get("/schema")
		if s.Format != journalFormat || bytes.Contains(schemaBody, []byte("\"projection\"")) != (stage == "candidate") {
			t.Fatal("profile or journal mismatch")
		}
		switch stage {
		case "prepare":
			save("schema", schemaBody)
			write("create")
			snap := page(get("/items?mode=SNAPSHOT"), 1)
			save("cursor", []byte(snap.Resume.Cursor))
		case "candidate":
			write("update")
			raw := get("/items?cursor=" + string(read("cursor")))
			page(raw, 2)
			save("reply", raw)
		case "return":
			if !bytes.Equal(schemaBody, read("schema")) {
				t.Fatal("changed v1 bytes")
			}
			raw := get("/items?cursor=" + string(read("cursor")))
			if !bytes.Equal(raw, read("reply")) {
				t.Fatal("retry changed")
			}
			next := *page(raw, 2).Next
			write("update")
			path := "/items?cursor=" + next
			last := get(path)
			page(last, 3)
			if !bytes.Equal(get(path), last) || len(s.Windows) != 2 {
				t.Fatal("return replay")
			}
		}
		if err := s.lock.Close(); err != nil {
			t.Fatal(err)
		}
		t.Log(name, stage, "OK")
	}
}
