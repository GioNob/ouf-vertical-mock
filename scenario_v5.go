package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	v5SUAPCollection    = "scia_vicinato"
	v5TributiCollection = "utenze_tari"
	v5ExpectedFile      = "expected-v5.json"
)

type v5Case struct {
	Kind       string   `json:"case"`
	SUAP       string   `json:"suapId"`
	Tributi    []string `json:"tributiIds"`
	Foglio     string   `json:"foglio"`
	Particella string   `json:"particella"`
}

type v5Expected struct {
	Seed  int64    `json:"seed"`
	Cases []v5Case `json:"cases"`
}

func seedV5(dir, rawSeed string, now time.Time) error {
	seed, err := strconv.ParseInt(rawSeed, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid V5 seed: %w", err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("V5 requires a new scenario directory: %w", err)
	}
	now = now.UTC()
	open := func(source string) (*store, error) {
		cfg := config{Dir: filepath.Join(dir, source), DomainFile: filepath.Join("examples", "domain-"+source+".json"),
			Seed: seed, Cycle: time.Minute, MaxLate: 10 * time.Minute, Retention: 7 * 24 * time.Hour}
		return openStore(cfg, func() time.Time { return now })
	}
	suap, err := open("suap")
	if err != nil {
		return err
	}
	defer suap.lock.Close()
	tributi, err := open("tributi")
	if err != nil {
		return err
	}
	defer tributi.lock.Close()

	cases := []v5Case{
		{Kind: "solo_suap", SUAP: "SCIA-FITT-000101", Tributi: []string{}},
		{Kind: "concorde", SUAP: "SCIA-FITT-000102", Tributi: []string{"TARI-FITT-000703"}},
		{Kind: "discordante", SUAP: "SCIA-FITT-000103", Tributi: []string{"TARI-FITT-000701"}},
		{Kind: "ambiguo", SUAP: "SCIA-FITT-000104", Tributi: []string{"TARI-FITT-000702", "TARI-FITT-000704"}},
	}
	base := func(field string, span uint64) int {
		return int(sample(seed, "v5", "", field, 0, 0) % span)
	}
	foglio := fmt.Sprintf("FITT-F%d", 1+base("foglio", 90))
	particellaStart := base("particella", 999)
	addressStart := base("indirizzo", 300)
	holderStart := base("piva", 900000)
	suapTx := transaction{Rates: map[string]rate{}}
	for name, collection := range suap.Collections {
		paused := collection.Rate
		paused.Count = 0
		suapTx.Rates[name] = paused
	}
	var tributiTx transaction
	for index := range cases {
		entry := &cases[index]
		entry.Foglio = foglio
		entry.Particella = fmt.Sprintf("FITT-P%d", 1+(particellaStart+index)%999)
		address := fmt.Sprintf("Via Fittizia delle Vetrine %d, Comune Immaginario", 1+(addressStart+index)%300)
		taxID := fmt.Sprintf("FITT-PIVA-%06d", 100000+(holderStart+index)%900000)
		if err := planV5Create(suap, &suapTx, now, v5SUAPCollection, entry.SUAP, map[string]string{
			"foglio_catastale": entry.Foglio, "particella_catastale": entry.Particella,
			"indirizzo_locale": address, "piva_dichiarante": taxID,
		}); err != nil {
			return err
		}
		if entry.Kind == "discordante" {
			taxID = fmt.Sprintf("FITT-PIVA-%06d", 100000+(holderStart+index+len(cases))%900000)
		}
		for _, id := range entry.Tributi {
			if err := planV5Create(tributi, &tributiTx, now, v5TributiCollection, id, map[string]string{
				"sezione_foglio": entry.Foglio, "numero_mappale": entry.Particella,
				"via_utenza": address, "piva_intestatario": taxID,
			}); err != nil {
				return err
			}
		}
	}
	if err := suap.commit(suapTx); err != nil {
		return err
	}
	var closed transaction
	for _, entry := range cases {
		if err := suap.plan(&closed, injection{Collection: v5SUAPCollection, Kind: "close", ID: entry.SUAP, Count: 1}, now); err != nil {
			return err
		}
	}
	if err := suap.commit(closed); err != nil {
		return err
	}
	if err := tributi.commit(tributiTx); err != nil {
		return err
	}
	return writeV5Expected(dir, v5Expected{Seed: seed, Cases: cases})
}

func planV5Create(target *store, tx *transaction, now time.Time, collection, id string, values map[string]string) error {
	configured := target.Collections[collection]
	if configured == nil {
		return fmt.Errorf("missing V5 collection %q", collection)
	}
	overrides := make(map[string]fixtureValue, len(values))
	for _, field := range configured.Versions[configured.Active].Fields {
		if value, ok := values[field.Name]; ok && field.Type == "string" {
			overrides[field.Name] = fixtureValue{Type: field.Type, Value: value}
		}
	}
	if len(overrides) != len(values) {
		return fmt.Errorf("missing native V5 fields in %q", collection)
	}
	return target.plan(tx, injection{Collection: collection, Kind: "create", Count: 1, ID: id, overrides: overrides}, now)
}

func writeV5Expected(dir string, expected v5Expected) error {
	file, err := os.OpenFile(filepath.Join(dir, v5ExpectedFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	return errors.Join(encoder.Encode(expected), file.Close())
}
