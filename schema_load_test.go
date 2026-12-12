package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

var samplesPath = flag.String("schema-samples", "", "write synthetic SCHEMA timings to a new CSV")

// Expand the approved test fixture in memory only. There is deliberately
// no production switch for arbitrary domains or extra properties.
func wideSchemaLab(t *testing.T, enabled bool) *lab {
	l := schemaLab(t, "sportelli", "v5-active")
	f := l.cfg.SchemaFixture
	d := l.Domain
	def := &d.Collections[0]
	doc := f.projection.Document
	for len(def.Fields) < 1000 {
		name := fmt.Sprintf("extra_%04d", len(def.Fields))
		def.Fields = append(def.Fields, sourceField{field: field{Name: name, Description: "Sintetico", Type: "boolean"}, Generator: generator{Kind: "boolean"}})
		doc["properties"].(object)[name] = object{"type": "boolean", "description": "Sintetico"}
		doc["required"] = append(doc["required"].([]string), name)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	cfg := l.cfg
	cfg.Dir = t.TempDir()
	cfg.DomainFile = filepath.Join(t.TempDir(), "wide.json")
	if err := os.WriteFile(cfg.DomainFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	f.domainHash = hashBytes(raw)
	f.native = def.schema()
	if !enabled {
		cfg.SchemaFixture = nil
	}
	if err := l.lock.Close(); err != nil {
		t.Fatal(err)
	}
	l.store, err = openStore(cfg, func() time.Time { return l.clock })
	if err != nil {
		t.Fatal(err)
	}
	l.command("inject", `{"collection":"sportelli","kind":"create","count":3000}`)
	if len(l.Collections["sportelli"].live) != 3000 {
		t.Fatal("population")
	}
	return l
}

func TestSchemaLoad(t *testing.T) {
	if *samplesPath == "" {
		t.Skip("opt in with -schema-samples")
	}
	out, err := os.OpenFile(*samplesPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fmt.Fprintln(out, "enabled,stage,process,user,status,bytes,us")
	const n, users = 3000, 100
	type sampleTime struct {
		code, size int
		us         int64
	}
	for _, enabled := range []bool{false, true} {
		l := wideSchemaLab(t, enabled)
		for _, stage := range []string{"schema", "page"} {
			// Off pages are a separate existing v1 stream. No v2 run.
			path := "/collections/sportelli/schema"
			if stage == "page" {
				path = "/collections/sportelli/items?mode=SNAPSHOT&limit=1"
			}
			var samples [n]sampleTime
			start := time.Now()
			for batch := range 2 {
				var wg sync.WaitGroup
				for u := range users {
					wg.Go(func() {
						for i := batch*n/2 + u; i < (batch+1)*n/2; i += users {
							r := httptest.NewRequest("GET", path, nil)
							r.Header.Set("Authorization", "Bearer reader")
							w := httptest.NewRecorder()
							tick := time.Now()
							time.Sleep(25 * time.Millisecond)
							l.ServeHTTP(w, r)
							time.Sleep(25 * time.Millisecond)
							samples[i] = sampleTime{w.Code, w.Body.Len(), time.Since(tick).Microseconds()}
						}
					})
				}
				wg.Wait()
				if batch == 0 {
					tick := time.Now()
					l.restart()
					t.Logf("enabled=%t %s drained 1500/1500 restart=%v pending=%d", enabled, stage, time.Since(tick), len(l.Pending))
				}
			}
			elapsed := time.Since(start)
			var times []int64
			var errors, limited int
			for i, x := range samples {
				if _, err := fmt.Fprintf(out, "%t,%s,%d,%d,%d,%d,%d\n", enabled, stage, i, i%users, x.code, x.size, x.us); err != nil {
					t.Fatal(err)
				}
				if x.code == 429 {
					limited++
				} else if x.code != 200 {
					errors++
				} else {
					times = append(times, x.us)
				}
			}
			if errors+limited != 0 {
				t.Fatalf("errors=%d 429=%d", errors, limited)
			}
			slices.Sort(times)
			t.Logf("enabled=%t %s procs=%d n=%d p99=%.3f ms elapsed=%v errors=%d 429=%d", enabled, stage, runtime.GOMAXPROCS(0), len(times), float64(times[2969])/1000, elapsed, errors, limited)
		}
	}
	if err := out.Sync(); err != nil {
		t.Fatal(err)
	}
}
