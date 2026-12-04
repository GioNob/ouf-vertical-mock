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

func TestV5Scenario(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	prepare := func(seed string) (v5Expected, []item, []item) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "v5")
		if err := seedV5(dir, seed, now); err != nil {
			t.Fatal(err)
		}
		if err := seedV5(dir, seed, now); err == nil {
			t.Fatal("V5 seed overwrote an existing directory")
		}
		body, err := os.ReadFile(filepath.Join(dir, "expected-v5.json"))
		if err != nil {
			t.Fatal(err)
		}
		var oracle v5Expected
		if err := json.Unmarshal(body, &oracle); err != nil {
			t.Fatal(err)
		}
		suap := readV5Source(t, dir, now, "suap", "scia_vicinato", "&status=EVASA", "TARI-FITT-",
			"aggiornamento_scia cf_impresa data_chiusura_scia data_invio_scia foglio_catastale id indirizzo_locale particella_catastale piva_dichiarante settore_merceologico stato_pratica superficie_vendita_mq")
		tributi := readV5Source(t, dir, now, "tributi", "utenze_tari", "", "SCIA-FITT-",
			"id numero_mappale piva_intestatario sezione_foglio superficie_tassabile_mq via_utenza")
		return oracle, suap, tributi
	}
	first, suap, tributi := prepare("73")
	repeated, sameSUAP, sameTributi := prepare("73")
	if first.Seed != 73 || !reflect.DeepEqual(first, repeated) || !reflect.DeepEqual(suap, sameSUAP) || !reflect.DeepEqual(tributi, sameTributi) {
		t.Fatal("same seed and clock produced different data or oracle")
	}
	other, otherSUAP, otherTributi := prepare("-74")
	if other.Seed != -74 || first.Cases[0].Foglio == other.Cases[0].Foglio && first.Cases[0].Particella == other.Cases[0].Particella {
		t.Fatal("different seed did not change native references")
	}
	assertV5Cases(t, first, suap, tributi)
	assertV5Cases(t, other, otherSUAP, otherTributi)
}

func readV5Source(t *testing.T, dir string, now time.Time, source, collection, status, otherPrefix, nativeFields string) []item {
	t.Helper()
	store, err := openStore(config{Dir: filepath.Join(dir, source), DomainFile: filepath.Join("examples", "domain-"+source+".json"),
		Cycle: time.Minute, MaxLate: 10 * time.Minute, Retention: 7 * 24 * time.Hour,
		ReadToken: sha256.Sum256([]byte("reader")), AdminToken: sha256.Sum256([]byte("admin"))}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer store.lock.Close()
	for name, entry := range store.Collections {
		if entry.Rate.Count != 0 {
			t.Fatalf("%s: generation is not paused", name)
		}
	}
	sourceLab := &lab{T: t, store: store, clock: now}
	base := "/collections/" + collection
	var snapshot, delta []item
	for _, path := range []string{"/collections", base + "/schema", base + "/items?mode=SNAPSHOT" + status, base + "/items"} {
		response := sourceLab.request("GET", path, "", "reader", 200)
		for _, forbidden := range []string{otherPrefix, "expected-v5", `"cases"`, `"suapId"`, `"tributiIds"`, "solo_suap", "concorde", "discordante", "ambiguo", "UrbanObjectId", "urn:ouf:"} {
			if strings.Contains(response.Body.String(), forbidden) {
				t.Errorf("%s: read surface exposed %q", path, forbidden)
			}
		}
		if strings.Contains(path, "/items") {
			items := decode[envelope](t, response).Items
			for _, entry := range items {
				if keys := slices.Sorted(maps.Keys(entry.Properties)); !slices.Equal(keys, strings.Fields(nativeFields)) {
					t.Errorf("%s: unexpected properties %v", path, keys)
				}
			}
			if strings.Contains(path, "SNAPSHOT") {
				snapshot = items
			} else {
				delta = items
			}
		}
	}
	for _, path := range []string{"/admin/expected?collection=", "/admin/expected/state?collection="} {
		sourceLab.request("GET", path+collection, "", "reader", 401)
	}
	sourceLab.request("GET", "/expected-v5.json", "", "reader", 404)
	rows := sourceLab.expected("collection=" + collection).Rows
	if len(rows) != len(delta) || len(delta) == 0 {
		t.Fatalf("%s: delta and admin ledger disagree: %d / %d", collection, len(delta), len(rows))
	}
	deltaHashes := map[string]int{}
	for _, entry := range delta {
		deltaHashes[itemHash(entry)]++
	}
	for _, row := range rows {
		if itemHash(row.Item) != row.ContentSha256 || deltaHashes[row.ContentSha256] == 0 {
			t.Errorf("%s: missing ledger item %s revision %d in delta", collection, row.Item.ID, row.Item.Revision)
		}
		deltaHashes[row.ContentSha256]--
	}
	return snapshot
}

func assertV5Cases(t *testing.T, oracle v5Expected, suap, tributi []item) {
	t.Helper()
	if len(suap) != 4 || len(tributi) != 4 || len(oracle.Cases) != 4 {
		t.Fatalf("expected four records per source and four cases, got %d / %d / %d", len(suap), len(tributi), len(oracle.Cases))
	}
	suapByID := map[string]item{}
	references := map[[2]any][]item{}
	for _, entry := range suap {
		suapByID[entry.ID] = entry
	}
	for _, entry := range tributi {
		key := [2]any{entry.Properties["sezione_foglio"], entry.Properties["numero_mappale"]}
		references[key] = append(references[key], entry)
	}
	remaining := map[string]int{"solo_suap": 0, "concorde": 1, "discordante": 1, "ambiguo": 2}
	for _, entry := range oracle.Cases {
		count, exists := remaining[entry.Kind]
		practice := suapByID[entry.SUAP]
		key := [2]any{entry.Foglio, entry.Particella}
		matches := references[key]
		if !exists || practice.Properties["stato_pratica"] != "EVASA" ||
			practice.Properties["foglio_catastale"] != key[0] || practice.Properties["particella_catastale"] != key[1] || len(matches) != count {
			t.Fatalf("unexpected case or native reference: %+v, %v, %v", entry, practice, matches)
		}
		delete(remaining, entry.Kind)
		delete(suapByID, entry.SUAP)
		delete(references, key)
		ids := make([]string, 0, len(matches))
		for _, tax := range matches {
			ids = append(ids, tax.ID)
			sameVAT := tax.Properties["piva_intestatario"] == practice.Properties["piva_dichiarante"]
			if tax.ID == practice.ID || tax.Properties["via_utenza"] != practice.Properties["indirizzo_locale"] || sameVAT != (entry.Kind != "discordante") {
				t.Errorf("%s: wrong native evidence for %s / %s", entry.Kind, practice.ID, tax.ID)
			}
		}
		if !slices.Equal(ids, entry.Tributi) {
			t.Errorf("%s: native matches %v, oracle %v", entry.Kind, ids, entry.Tributi)
		}
	}
	if len(remaining)+len(suapByID)+len(references) != 0 {
		t.Fatal("oracle does not cover all cases and records")
	}
}
