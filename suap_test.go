package main

import (
	"crypto/sha256"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const suapItems = "/collections/scia_vicinato/items"

func newSUAPLab(t *testing.T) *lab {
	t.Helper()
	return newSUAPLabWithFixtures(t, false)
}

func newSUAPLabWithFixtures(t *testing.T, fixtures bool) *lab {
	t.Helper()
	l := &lab{T: t, clock: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	domain, err := os.ReadFile("examples/domain-suap.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "domain.json")
	if err := os.WriteFile(path, domain, 0600); err != nil {
		t.Fatal(err)
	}
	c := config{Dir: t.TempDir(), DomainFile: path, Retention: 7 * 24 * time.Hour,
		Cycle: time.Minute, MaxLate: 10 * time.Minute, V3Fixtures: fixtures, Seed: 73,
		ReadToken: sha256.Sum256([]byte("reader")), AdminToken: sha256.Sum256([]byte("admin"))}
	l.store, err = openStore(c, func() time.Time { return l.clock })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.lock.Close() })
	return l
}

func TestSUAPNativeContract(t *testing.T) {
	l := newSUAPLab(t)
	type discovery struct {
		Collection, StateField, SchemaVersion, FieldsSha256 string
		States, Key                                         []string
		Fields                                              []field
		Geometry                                            *geometry
	}
	catalog := decode[struct{ Collections []discovery }](t, l.request("GET", "/collections", "", "reader", 200))
	if len(catalog.Collections) != 2 {
		t.Fatalf("want two native procedure types, got %+v", catalog)
	}
	profiles := []struct {
		name, stateField string
		states, fields   []string
	}{
		{"aut_carburanti", "esito_iter", []string{"ISTR", "DEFIN", "RIATT"},
			strings.Fields("cod_fisc_richiedente codice_miscela data_definizione data_domanda esito_iter id numero_erogatori partita_iva_gestore riferimento_mappale ubicazione_impianto ultima_variazione")},
		{"scia_vicinato", "stato_pratica", []string{"RICEVUTA", "EVASA", "RIESAME"},
			strings.Fields("aggiornamento_scia cf_impresa data_chiusura_scia data_invio_scia foglio_catastale id indirizzo_locale particella_catastale piva_dichiarante settore_merceologico stato_pratica superficie_vendita_mq")},
	}
	for i, profile := range profiles {
		t.Run(profile.name, func(t *testing.T) {
			root := "/collections/" + profile.name
			entry := catalog.Collections[i]
			sc := decode[discovery](t, l.request("GET", root+"/schema", "", "reader", 200))
			if entry.Collection != profile.name || sc.Collection != entry.Collection || sc.SchemaVersion != entry.SchemaVersion ||
				sc.FieldsSha256 != entry.FieldsSha256 || sc.Geometry != nil || !slices.Equal(sc.Key, []string{"id"}) ||
				entry.StateField != profile.stateField || sc.StateField != entry.StateField ||
				!slices.Equal(entry.States, profile.states) || !slices.Equal(sc.States, profile.states) {
				t.Fatalf("inconsistent native discovery: %+v / %+v", entry, sc)
			}
			var fields []string
			for _, f := range sc.Fields {
				fields = append(fields, f.Name)
			}
			if !slices.Equal(fields, profile.fields) {
				t.Fatalf("unexpected native schema: %v", fields)
			}
			existing := l.Collections[profile.name].Versions[sc.SchemaVersion]
			changed := *existing.Lifecycle
			changed.Closed += "_NUOVO"
			existing.Lifecycle = &changed
			if existing.version() == sc.SchemaVersion || digest(existing.Fields) != sc.FieldsSha256 {
				t.Fatal("state codes must affect schemaVersion independently of fieldsSha256")
			}
			id := l.inject(profile.name, "create", "").Rows[0].Item.ID
			for _, query := range []string{"?mode=SNAPSHOT", "?mode=CURSOR"} {
				page := decode[struct{ Items []object }](t, l.request("GET", root+"/items"+query, "", "reader", 200))
				if len(page.Items) != 1 {
					t.Fatalf("unexpected payload: %+v", page)
				}
				it := page.Items[0]
				props, ok := it["properties"].(map[string]any)
				if !ok || !slices.Equal(slices.Sorted(maps.Keys(props)), profile.fields) ||
					!slices.Equal(slices.Sorted(maps.Keys(it)), []string{"changedAt", "id", "op", "properties", "revision"}) ||
					it["id"] != id || props["id"] != id || props[profile.stateField] != profile.states[0] {
					t.Fatalf("expected only the source envelope and native payload: %+v", it)
				}
				for name, value := range props {
					if s, ok := value.(string); ok && (strings.Contains(s, "://") ||
						((strings.Contains(name, "fisc") || strings.HasPrefix(name, "cf_") ||
							strings.Contains(name, "iva")) && !strings.HasPrefix(s, "FITT-"))) {
						t.Fatalf("unexpected sample value %s=%q", name, s)
					}
				}
			}
			l.request("GET", root+"/items?status=SCONOSCIUTO", "", "reader", 400)
			l.request("POST", "/admin/schema", `{"collection":"`+profile.name+`","action":"remove","name":"`+profile.stateField+`"}`, "admin", 400)
		})
	}
}

func TestSUAPFilteredDeltaCloseRectifyReopen(t *testing.T) {
	l := newSUAPLab(t)
	const collection = "scia_vicinato"
	created := l.inject(collection, "create", "SCIA-FITT-A").Rows[0].Item
	l.inject(collection, "create", "SCIA-FITT-B")
	l.request("POST", "/admin/inject", `{"collection":"scia_vicinato","kind":"reopen","id":"SCIA-FITT-A"}`, "admin", 409)
	snapshot := l.page(suapItems + "?mode=SNAPSHOT&status=EVASA")
	if len(snapshot.Items) != 0 || snapshot.Resume == nil || snapshot.Resume.Cursor == "" {
		t.Fatalf("expected an empty closed-only snapshot with cursor: %+v", snapshot)
	}
	l.clock = l.clock.AddDate(0, 0, 1)
	l.inject(collection, "close", created.ID)
	l.request("POST", "/admin/inject", `{"collection":"scia_vicinato","kind":"close","id":"SCIA-FITT-A"}`, "admin", 409)
	poll := suapItems + "?cursor=" + snapshot.Resume.Cursor
	l.request("GET", poll+"&status=RICEVUTA", "", "reader", 400)
	closed := l.page(poll + "&status=EVASA")
	snapshot = l.page(suapItems + "?mode=SNAPSHOT&status=EVASA")
	if len(closed.Items) != 1 || closed.Next == nil || !reflect.DeepEqual(snapshot.Items, closed.Items) {
		t.Fatalf("closure must enter the selected scope: %+v / %+v", closed, snapshot)
	}
	l.clock = l.clock.AddDate(0, 0, 1)
	rectified := l.inject(collection, "update", created.ID).Rows[0].Item
	l.inject(collection, "update", "SCIA-FITT-B")
	l.clock = l.clock.AddDate(0, 0, 1)
	l.inject(collection, "reopen", created.ID)
	l.restart()
	poll = suapItems + "?limit=1&cursor=" + *closed.Next
	page := l.page(poll)
	if !page.HasMore || page.Next == nil || !reflect.DeepEqual(page.Items, []item{rectified}) {
		t.Fatalf("expected only the in-scope rectification on the first delta page: %+v", page)
	}
	exit := l.page(suapItems + "?cursor=" + *page.Next)
	if exit.HasMore || len(exit.Items) != 1 || !reflect.DeepEqual(l.page(poll), page) ||
		!reflect.DeepEqual(l.page(suapItems+"?cursor="+*page.Next), exit) {
		t.Fatalf("expected a replayable reopening on the second delta page: %+v", exit)
	}
	previous := created
	for i, want := range []struct {
		row    item
		state  string
		closed any
	}{
		{closed.Items[0], "EVASA", "2026-05-02"},
		{rectified, "EVASA", "2026-05-02"},
		{exit.Items[0], "RIESAME", nil},
	} {
		it := want.row
		if it.Op != "UPSERT" || it.ID != created.ID || it.Revision != int64(i+2) || !it.ChangedAt.After(previous.ChangedAt) ||
			it.Properties["stato_pratica"] != want.state || it.Properties["data_invio_scia"] != "2026-05-01" ||
			it.Properties["data_chiusura_scia"] != want.closed || it.Properties["piva_dichiarante"] != created.Properties["piva_dichiarante"] {
			t.Fatalf("unexpected lifecycle revision: %+v", it)
		}
		previous = it
	}
	if closed.Items[0].Properties["aggiornamento_scia"] == rectified.Properties["aggiornamento_scia"] ||
		closed.Items[0].Properties["superficie_vendita_mq"] == rectified.Properties["superficie_vendita_mq"] {
		t.Fatal("rectification did not update the native record")
	}
	if p := l.page(suapItems + "?mode=SNAPSHOT&status=EVASA"); len(p.Items) != 0 {
		t.Fatalf("closed-only snapshot retained a reopened practice: %+v", p)
	}
	open := l.page(suapItems + "?mode=SNAPSHOT&status=RIESAME,RICEVUTA&limit=1")
	if !open.HasMore || open.Next == nil {
		t.Fatalf("expected paginated multi-state snapshot: %+v", open)
	}
	end := l.page(suapItems + "?mode=SNAPSHOT&status=RICEVUTA,RIESAME&page=" + *open.Next)
	if len(end.Items) != 1 || end.Items[0].ID != created.ID || *open.SnapshotID != *end.SnapshotID {
		t.Fatalf("snapshot did not preserve the status selection: %+v", end)
	}
	l.clock = l.clock.AddDate(0, 0, 1)
	reclosed := l.inject(collection, "close", created.ID).Rows[0].Item
	if reclosed.Properties["data_chiusura_scia"] != "2026-05-05" {
		t.Fatalf("reclosure did not set a new native date: %+v", reclosed)
	}
	l.inject(collection, "delete", created.ID)
	deleted := l.page(suapItems + "?cursor=" + *exit.Next)
	if len(deleted.Items) != 2 || deleted.Items[0].Op != "UPSERT" || deleted.Items[1].Op != "DELETE" || deleted.Items[1].ID != created.ID {
		t.Fatalf("expected reclosure and tombstone in the closed-only delta: %+v", deleted)
	}
}

func TestSUAPGeneratorProducesLifecycle(t *testing.T) {
	l := newSUAPLab(t)
	for range 30 {
		l.clock = l.clock.Add(time.Minute)
		if err := l.cycle(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"scia_vicinato", "aut_carburanti"} {
		lifecycle := l.Collections[name].Definition.Lifecycle
		seen := map[string]bool{}
		for _, row := range l.expected("collection=" + name + "&limit=5000").Rows {
			if row.Origin != "GENERATED" {
				continue
			}
			status := row.Item.Properties[lifecycle.StateField]
			switch row.Kind {
			case "CREATE":
				seen[row.Kind] = status == lifecycle.Initial
			case "CLOSE":
				seen[row.Kind] = status == lifecycle.Closed && row.Item.Properties[lifecycle.ClosedField] != nil
			case "UPDATE":
				if status == lifecycle.Closed {
					seen[row.Kind] = true
				}
			case "REOPEN":
				seen[row.Kind] = status == lifecycle.Reopened && row.Item.Properties[lifecycle.ClosedField] == nil
			}
		}
		for _, kind := range []string{"CREATE", "CLOSE", "UPDATE", "REOPEN"} {
			if !seen[kind] {
				t.Errorf("%s: missing valid generated %s", name, kind)
			}
		}
	}
}

func TestSUAPFilteredCursorExpiresAfterStatusChange(t *testing.T) {
	l := newSUAPLab(t)
	filtered := l.page(suapItems + "?status=EVASA")
	unfiltered := l.page(suapItems)
	domain, err := os.ReadFile(l.cfg.DomainFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(domain), `"closed": "EVASA"`, `"closed": "CONCLUSA"`, 1)
	if err := os.WriteFile(l.cfg.DomainFile, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	l.command("reset", `{"reloadDomain":true}`)
	l.page(suapItems + "?status=CONCLUSA")
	l.request("GET", suapItems+"?status=EVASA", "", "reader", 400)
	l.expiry(suapItems+"?cursor="+*unfiltered.Next, "reader", "EPOCH_CHANGED")
	l.expiry(suapItems+"?cursor="+*filtered.Next, "reader", "EPOCH_CHANGED")
	l.expiry(suapItems+"?cursor="+*filtered.Next+"&status=EVASA", "reader", "EPOCH_CHANGED")
}

func TestSUAPConflictInvertsUnknownTombstone(t *testing.T) {
	l := newSUAPLabWithFixtures(t, true)
	const collection, id = "scia_vicinato", "SCIA-FITT-SCONOSCIUTA"
	tombstone := l.inject(collection, "tombstone", id).Rows[0]
	l.restart()
	conflict := l.inject(collection, "conflict", id).Rows[0]
	deleted, inverted := tombstone.Item, conflict.Item
	if conflict.Kind != "CONFLICT" || deleted.Op != "DELETE" || inverted.Op != "UPSERT" ||
		inverted.ID != deleted.ID || inverted.Revision != deleted.Revision || !inverted.ChangedAt.Equal(deleted.ChangedAt) ||
		inverted.Properties["stato_pratica"] != "RICEVUTA" || inverted.Properties["data_invio_scia"] != "2026-05-01" ||
		inverted.Properties["data_chiusura_scia"] != nil || conflict.ContentSha256 == tombstone.ContentSha256 {
		t.Fatalf("expected a conflicting native UPSERT at the tombstone position: %+v / %+v", tombstone, conflict)
	}
	if page := l.page(suapItems); !reflect.DeepEqual(page.Items, []item{deleted, inverted}) {
		t.Fatalf("expected both arrivals in the delta: %+v", page.Items)
	}
	if page := l.page(suapItems + "?mode=SNAPSHOT"); !reflect.DeepEqual(page.Items, []item{deleted}) {
		t.Fatalf("conflict changed the source snapshot: %+v", page.Items)
	}
	if rows := l.expected("collection=" + collection).Rows; !reflect.DeepEqual(rows, []ledgerRow{tombstone, conflict}) {
		t.Fatalf("unexpected tombstone and conflict ledger rows: %+v", rows)
	}
}

func TestSUAPExpectedLifecycleKindsMatchContract(t *testing.T) {
	l := newSUAPLab(t)
	const collection, id = "scia_vicinato", "SCIA-FITT-REGISTRO"
	l.inject(collection, "create", id)
	l.inject(collection, "close", id)
	l.inject(collection, "reopen", id)
	rows := l.expected("collection=" + collection).Rows
	if len(rows) != 3 || rows[0].Kind != "CREATE" || rows[1].Kind != "CLOSE" || rows[2].Kind != "REOPEN" {
		t.Fatalf("unexpected lifecycle ledger rows: %+v", rows)
	}

	contract, err := os.ReadFile("docs/CONTRACT.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(contract), "### 6.2 ")
	_, example, _ := strings.Cut(section, "```json")
	example, _, _ = strings.Cut(example, "```")
	var documented struct{ Rows []struct{ Kind string } }
	if err := json.Unmarshal([]byte(example), &documented); err != nil || len(documented.Rows) != 1 {
		t.Fatalf("invalid /admin/expected contract example: %v", err)
	}
	kinds := strings.Split(documented.Rows[0].Kind, "|")
	for _, row := range rows {
		if !slices.Contains(kinds, row.Kind) {
			t.Errorf("/admin/expected contract is missing kind %s", row.Kind)
		}
	}
}

func TestSUAPIDNotReusedAfterCompactionOrReset(t *testing.T) {
	l := newSUAPLab(t)
	const collection = "aut_carburanti"
	id := l.inject(collection, "create", "").Rows[0].Item.ID
	reuse := `{"collection":"aut_carburanti","kind":"create","id":"` + id + `"}`
	l.request("POST", "/admin/inject", reuse, "admin", 409)
	l.inject(collection, "delete", id)
	l.request("POST", "/admin/inject", reuse, "admin", 409)
	l.clock = l.clock.Add(8 * 24 * time.Hour)
	l.restart()
	if l.Floor != l.head() {
		t.Fatal("the test must compact the expired tombstone")
	}
	l.request("POST", "/admin/inject", reuse, "admin", 409)
	other := l.inject(collection, "create", "AUT-FITT-ATTIVA").Rows[0].Item.ID
	l.command("reset", `{"reloadDomain":true}`)
	l.restart()
	l.request("POST", "/admin/inject", reuse, "admin", 409)
	l.request("POST", "/admin/inject", `{"collection":"aut_carburanti","kind":"create","id":"`+other+`"}`, "admin", 409)
	if got := l.inject(collection, "create", "").Rows[0].Item.ID; got == id || got == other {
		t.Fatalf("generated identifier was reused after reset: %s", got)
	}
	l.inject("scia_vicinato", "create", id)
}
