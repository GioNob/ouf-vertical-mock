package main

import (
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"
)

func (s v3Suite) run(t *testing.T, fullMock bool, selected string) {
	t.Helper()
	collections := s.catalog(t)
	if selected != "" {
		collections = slices.DeleteFunc(collections, func(c v3Collection) bool { return c.Collection != selected })
		v3Require(t, len(collections) == 1, "selected collection unavailable")
	}
	t.Run("PublicEnvelopes", func(t *testing.T) {
		for _, c := range collections {
			t.Run(c.Collection, func(t *testing.T) {
				sc := s.schema(t, c)
				v3Require(t, c.SchemaVersion == sc.SchemaVersion, "catalog and /schema versions differ")
				for _, mode := range c.DeltaModes {
					switch mode {
					case "SNAPSHOT":
						s.snapshotPage(t, c, "")
					case "CURSOR":
						s.cursorPage(t, c, "")
					case "WATERMARK":
						s.watermarkPage(t, c, "")
					default:
						t.Fatalf("unknown delta mode %q", mode)
					}
				}
			})
		}
	})
	t.Run("ControlledScenarios", func(t *testing.T) {
		if s.fixture == nil {
			t.Skip("OUF_CONFORMANCE_DRIVER is unset")
		}
		for _, scenario := range []struct {
			name, deletions string
			modes           []string
			run             func(v3Suite, *testing.T, v3Collection)
		}{
			{"R1_R2_R3_R4_R5_R6_R7_R8_R13_and_exact_int64", "EXPLICIT", []string{"CURSOR"}, v3Suite.eventRules},
			{"R1_R9_complete_snapshot_and_resume", "", []string{"SNAPSHOT"}, v3Suite.snapshotRules},
			{"R10_R11_absence_and_snapshot_generation", "SNAPSHOT_ABSENCE", []string{"SNAPSHOT"}, v3Suite.absenceRules},
			{"R12_events_on_both_sides_of_absence", "SNAPSHOT_ABSENCE", []string{"SNAPSHOT"}, v3Suite.absenceEvents},
			{"R14_first_tombstone_before_delayed_update", "EXPLICIT", []string{"CURSOR", "SNAPSHOT"}, v3Suite.bootstrapTombstone},
			{"R14_first_tombstone_in_delta", "EXPLICIT", []string{"CURSOR"}, v3Suite.deltaTombstone},
			{"R2_R4_R6_ROW_provenance", "EXPLICIT", []string{"CURSOR"}, v3Suite.rowProvenance},
			{"G7_G10_retention_and_epoch_change", "", []string{"CURSOR"}, v3Suite.retentionAndEpoch},
			{"G4_G5_G6_watermark_replay_delay_and_duplicates", "", []string{"WATERMARK"}, v3Suite.watermarkRules},
		} {
			t.Run(scenario.name, func(t *testing.T) {
				applicable := false
				for _, c := range collections {
					if scenario.deletions != "" && c.Deletions != scenario.deletions {
						continue
					}
					if slices.ContainsFunc(scenario.modes, func(mode string) bool { return !slices.Contains(c.DeltaModes, mode) }) {
						continue
					}
					if scenario.name == "R12_events_on_both_sides_of_absence" &&
						!slices.Contains(c.DeltaModes, "CURSOR") && !slices.Contains(c.DeltaModes, "WATERMARK") {
						continue
					}
					applicable = true
					t.Run(c.Collection, func(t *testing.T) {
						s.do(t, "prepare", c.Collection, object{"scenario": scenario.name})
						scenario.run(s, t, s.collection(t, c.Collection))
					})
				}
				if applicable {
					return
				}
				if fullMock {
					t.Fatal("mock has no collection for this scenario")
				}
				t.Skip("collection capabilities do not cover this scenario")
			})
		}
	})
}

func v3Token(t *testing.T, token *string) string {
	t.Helper()
	v3Require(t, token != nil && *token != "", "missing continuation token")
	return *token
}

func v3Query(mode, position, token string) url.Values {
	q := url.Values{"mode": {mode}, "limit": {"1"}}
	if token != "" {
		q.Set(position, token)
	}
	return q
}

func (s v3Suite) cursorPage(t *testing.T, c v3Collection, cursor string) v3Page {
	t.Helper()
	p := s.page(t, c, "CURSOR", v3Query("CURSOR", "cursor", cursor))
	v3Token(t, p.Next)
	return p
}

func (s v3Suite) watermarkPage(t *testing.T, c v3Collection, token string) v3Page {
	t.Helper()
	q := v3Query("WATERMARK", "cursor", token)
	if token == "" {
		since := time.Unix(0, 0).UTC()
		if c.RetainedFrom != nil {
			since = *c.RetainedFrom
		}
		q.Set("changedSince", since.Format(time.RFC3339Nano))
	}
	p := s.page(t, c, "WATERMARK", q)
	if p.HasMore {
		v3Token(t, p.Next)
	} else {
		v3Require(t, p.Next == nil, "final WATERMARK page must have next=null")
	}
	return p
}

func (s v3Suite) snapshotPage(t *testing.T, c v3Collection, token string) v3Page {
	t.Helper()
	p := s.page(t, c, "SNAPSHOT", v3Query("SNAPSHOT", "page", token))
	v3Token(t, p.SnapshotID)
	v3Require(t, !p.SnapshotAt.IsZero() && p.SnapshotComplete != nil && *p.SnapshotComplete == !p.HasMore,
		"snapshot lacked a coherent cut or completion indicator")
	if p.HasMore {
		v3Token(t, p.Next)
		v3Require(t, p.Resume == nil, "partial snapshot offered resume")
	} else {
		v3Require(t, p.Next == nil && p.Resume != nil && p.Resume.SnapshotAt.Equal(p.SnapshotAt), "final snapshot cut differs from resume")
		if slices.Contains(c.DeltaModes, "CURSOR") {
			v3Require(t, p.Resume.Cursor != "", "missing snapshot resume.cursor")
		}
		if slices.Contains(c.DeltaModes, "WATERMARK") {
			lateness, err := duration(c.MaxLateness)
			since, parseErr := time.Parse(time.RFC3339Nano, p.Resume.Watermark["changedSince"])
			v3Require(t, err == nil && parseErr == nil && since.Equal(p.SnapshotAt.Add(-lateness)) &&
				p.Resume.Watermark["afterId"] == "", "snapshot resume.watermark is not the declared safe lower bound")
		}
	}
	return p
}

func (s v3Suite) completeSnapshot(t *testing.T, c v3Collection, first v3Page) []v3Page {
	t.Helper()
	pages := []v3Page{first}
	seen := map[string]bool{}
	for p := first; p.HasMore; {
		token := v3Token(t, p.Next)
		v3Require(t, len(pages) < 100 && !seen[token], "snapshot failed to advance")
		seen[token] = true
		p = s.snapshotPage(t, c, token)
		v3Require(t, *p.SnapshotID == *first.SnapshotID && p.SnapshotAt.Equal(first.SnapshotAt) &&
			p.SchemaVersion == first.SchemaVersion && p.FieldsSha256 == first.FieldsSha256, "snapshot changed cut or schema between pages")
		sameV3Replay(t, p, s.snapshotPage(t, c, token))
		pages = append(pages, p)
	}
	return pages
}

func sameV3Replay(t *testing.T, original, replay v3Page) {
	t.Helper()
	v3Require(t, original.SchemaVersion == replay.SchemaVersion && original.FieldsSha256 == replay.FieldsSha256 &&
		original.HasMore == replay.HasMore && reflect.DeepEqual(original.Items, replay.Items),
		"replay changed the items, their order or the schema")
	v3Require(t, reflect.DeepEqual(original.SnapshotID, replay.SnapshotID) && original.SnapshotAt.Equal(replay.SnapshotAt),
		"replay changed the snapshot cut")
}

func (s v3Suite) inject(t *testing.T, c v3Collection, kind, id string, args object) {
	t.Helper()
	args = maps.Clone(args)
	if args == nil {
		args = object{}
	}
	args["kind"], args["id"] = kind, id
	s.do(t, "inject", c.Collection, args)
}

func (s v3Suite) advance(t *testing.T, by string) {
	t.Helper()
	s.do(t, "clock", "", object{"advance": by})
}

func v3Delay(t *testing.T, c v3Collection) time.Duration {
	t.Helper()
	limit, err := duration(c.MaxLateness)
	v3Require(t, err == nil, "invalid maxLateness for %s", c.Collection)
	return min(2*time.Second, limit)
}

func onlyV3Item(t *testing.T, p v3Page, id string, wantRevision int64, op string) v3Item {
	t.Helper()
	v3Require(t, len(p.Items) == 1, "expected one %s for %s, received %d items", op, id, len(p.Items))
	it := p.Items[0]
	v3Require(t, it.ID == id && it.Op == op, "got %s for %s, wanted %s for %s", it.Op, it.ID, op, id)
	if wantRevision != 0 {
		v3Require(t, it.Revision == wantRevision, "%s revision: got %d, wanted %d", id, it.Revision, wantRevision)
	}
	return it
}

func (s v3Suite) eventRules(t *testing.T, c v3Collection) {
	const (
		id    = "v3-events"
		first = int64(9007199254740992)
	)
	m := newV3Oracle()
	cursor := v3Token(t, s.cursorPage(t, c, "").Next)
	pull := func(rev int64, op, outcome string) (v3Page, v3Item) {
		p := s.cursorPage(t, c, cursor)
		it := onlyV3Item(t, p, id, rev, op)
		m.observe(t, p, it, "EVENT", 0, outcome)
		v3Require(t, !p.HasMore, "isolated event fixture leaked another arrival")
		cursor = v3Token(t, p.Next)
		return p, it
	}

	var create object
	var wantFirst, wantUpdate, wantReactivation int64
	if s.exactRevisions {
		create = object{"revision": first}
		wantFirst, wantUpdate, wantReactivation = first, first+1, math.MaxInt64
	}
	s.inject(t, c, "create", id, create)
	start := cursor
	p, original := pull(wantFirst, "UPSERT", "APPLIED") // R1
	replay := s.cursorPage(t, c, start)
	sameV3Replay(t, p, replay)
	initial := m.state(c.Epoch, id)
	m.observe(t, replay, replay.Items[0], "EVENT", 0, "DUPLICATE") // R2, same position
	s.inject(t, c, "duplicate", id, nil)
	_, repeated := pull(original.Revision, "UPSERT", "DUPLICATE") // R2, separate arrival
	v3Require(t, repeated.hash() == original.hash() && m.state(c.Epoch, id) == initial && len(m.effects) == 1, "replay produced effects")

	s.do(t, "schema", c.Collection, object{"action": "add", "name": "v3_extra", "type": "boolean"})
	s.inject(t, c, "duplicate", id, nil)
	alternate, _ := pull(original.Revision, "UPSERT", "DUPLICATE_REPUBLISHED") // R3
	v3Require(t, alternate.SchemaVersion != p.SchemaVersion, "fixture did not change the rendition")
	v3Require(t, m.state(c.Epoch, id) == initial && len(m.effects) == 1, "new rendition replaced current state")
	s.do(t, "schema", c.Collection, object{"action": "revert", "version": p.SchemaVersion})
	s.inject(t, c, "update", id, nil)
	_, newer := pull(wantUpdate, "UPSERT", "APPLIED") // R6
	v3Require(t, m.state(c.Epoch, id).binding == initial.binding && newer.Revision > original.Revision, "R6 lost its binding or did not advance")
	before := m.state(c.Epoch, id)
	conflictRevision := original.Revision
	if v3Delay(t, c) == 0 {
		conflictRevision = newer.Revision
	}
	// The cursor is held at the last confirmed position on either occurrence.
	s.inject(t, c, "conflict", id, object{"revision": conflictRevision})
	for range 2 {
		conflicted := s.cursorPage(t, c, cursor)
		it := onlyV3Item(t, conflicted, id, conflictRevision, "DELETE")
		m.observe(t, conflicted, it, "EVENT", 0, "CONFLICT") // R4 precedes R3 and R5
		v3Require(t, m.state(c.Epoch, id) == before && len(m.effects) == 2, "conflicting replay changed the current state")
	}
	// Isolate later semantic rules from the deliberately unresolved conflict.
	s.do(t, "prepare", c.Collection, object{"scenario": "R5_R7_R8_R13"})
	c = s.collection(t, c.Collection)
	m = newV3Oracle()
	cursor = v3Token(t, s.cursorPage(t, c, "").Next)
	s.inject(t, c, "create", id, nil)
	_, created := pull(0, "UPSERT", "APPLIED")
	initial = m.state(c.Epoch, id)
	delay := v3Delay(t, c)
	if delay > 0 {
		s.inject(t, c, "late", id, object{"lateness": iso(delay)})
	}
	s.inject(t, c, "delete", id, nil)
	_, deleted := pull(0, "DELETE", "RETIRED") // R7
	v3Require(t, deleted.Revision > created.Revision, "tombstone did not advance the revision")
	retired := m.state(c.Epoch, id)
	if delay > 0 {
		s.advance(t, iso(delay))
		_, late := pull(0, "UPSERT", "SUPERSEDED") // R5, after the tombstone
		v3Require(t, late.Revision > created.Revision && late.Revision < deleted.Revision && m.state(c.Epoch, id) == retired,
			"late update has the wrong revision or resurrected the object")
	}
	v3Require(t, retired.binding == initial.binding && retired.hash == "", "tombstone lost binding or retained content")
	s.inject(t, c, "tombstone", id, nil)
	_, tombstone := pull(0, "DELETE", "REVISION_ADVANCED") // R13
	s.inject(t, c, "duplicate", id, object{"revision": tombstone.Revision})
	pull(tombstone.Revision, "DELETE", "DUPLICATE")
	v3Require(t, len(m.effects) == 3 && m.state(c.Epoch, id).revision == tombstone.Revision && m.state(c.Epoch, id).retiredBy == "EVENT",
		"R13 neither advances twice nor retires twice")
	create = nil
	if s.exactRevisions {
		create = object{"revision": wantReactivation}
	}
	s.inject(t, c, "create", id, create)
	_, reactivated := pull(wantReactivation, "UPSERT", "REACTIVATED") // R8
	v3Require(t, reactivated.Revision > tombstone.Revision && len(m.effects) == 4 &&
		m.state(c.Epoch, id).binding == retired.binding && m.state(c.Epoch, id).retiredBy == "",
		"reactivation did not preserve the binding")
}

func (s v3Suite) snapshotRules(t *testing.T, c v3Collection) {
	const a, b, after = "v3-a", "v3-b", "v3-after-cut"
	s.inject(t, c, "create", a, nil)
	s.inject(t, c, "create", b, nil)
	first := s.snapshotPage(t, c, "")
	v3Require(t, first.HasMore, "fixture requires a multi-page snapshot")
	s.inject(t, c, "create", after, nil)
	pages := s.completeSnapshot(t, c, first)
	m := newV3Oracle()
	m.snapshot(t, pages, 1, map[string]string{a: "APPLIED", b: "APPLIED"}) // R1, PRESENCE
	initial := m.state(c.Epoch, a)
	if slices.Contains(c.DeltaModes, "CURSOR") {
		p := s.cursorPage(t, c, pages[len(pages)-1].Resume.Cursor)
		onlyV3Item(t, p, after, 0, "UPSERT")
		v3Require(t, !p.HasMore, "snapshot resume covered arrivals on the wrong side of its cut")
	}
	next := s.completeSnapshot(t, c, s.snapshotPage(t, c, ""))
	m.snapshot(t, next, 2, map[string]string{a: "SEEN", b: "SEEN", after: "APPLIED"}) // R9
	v3Require(t, m.state(c.Epoch, a).revision == initial.revision && m.state(c.Epoch, a).seen == 2 && len(m.effects) == 3,
		"SEEN created a revision or an effect")
}

func (s v3Suite) absenceRules(t *testing.T, c v3Collection) {
	const id, companion = "v3-missing", "v3-witness"
	s.inject(t, c, "create", id, nil)
	s.advance(t, "PT1S")
	s.inject(t, c, "create", companion, nil)
	m := newV3Oracle()
	m.snapshot(t, s.completeSnapshot(t, c, s.snapshotPage(t, c, "")), 1,
		map[string]string{id: "APPLIED", companion: "APPLIED"})
	active := m.state(c.Epoch, id)
	s.inject(t, c, "hide", id, nil)
	absent := s.completeSnapshot(t, c, s.snapshotPage(t, c, ""))
	m.snapshot(t, absent, 2, map[string]string{id: "RETIRED", companion: "SEEN"}) // R10
	retired := m.state(c.Epoch, id)
	v3Require(t, retired.retiredBy == "ABSENCE" && retired.absenceAt.Equal(absent[0].SnapshotAt) &&
		retired.revision == active.revision && retired.binding == active.binding && retired.hash == "", "invalid absence evidence")

	s.inject(t, c, "show", id, nil)
	partial := s.snapshotPage(t, c, "")
	onlyV3Item(t, partial, id, active.revision, "UPSERT")
	v3Require(t, partial.HasMore && m.stageSnapshot(t, partial, 3, nil) == "WAITING" &&
		m.state(c.Epoch, id) == retired, "partial generation must not reactivate")
	s.do(t, "schema", c.Collection, object{"action": "add", "name": "v3_extra", "type": "boolean"})
	interrupted := s.snapshotPage(t, c, v3Token(t, partial.Next))
	v3Require(t, interrupted.SchemaVersion != partial.SchemaVersion && m.stageSnapshot(t, interrupted, 3, nil) == "ABORTED" &&
		m.state(c.Epoch, id) == retired,
		"changed schema must invalidate the generation without applying its candidate")
	s.do(t, "schema", c.Collection, object{"action": "revert", "version": partial.SchemaVersion})
	complete := s.completeSnapshot(t, c, s.snapshotPage(t, c, ""))
	for i, p := range complete {
		want := "WAITING"
		if i == len(complete)-1 {
			want = "COMPLETE"
		}
		got := m.stageSnapshot(t, p, 4, map[string]string{id: "REACTIVATED", companion: "SEEN"}) // R11
		v3Require(t, got == want, "generation 4 transitioned to %s, wanted %s", got, want)
	}
	restored := m.state(c.Epoch, id)
	v3Require(t, restored.binding == active.binding && restored.revision == active.revision && restored.seen == 4 &&
		restored.retiredBy == "" && len(m.effects) == 4, "complete generation did not reactivate the historical binding")
}

func (s v3Suite) absenceEvents(t *testing.T, c v3Collection) {
	const id = "v3-absence-events"
	delay := v3Delay(t, c)
	if delay == 0 {
		t.Skip("source declares zero maxLateness")
	}
	s.inject(t, c, "create", id, nil)
	m := newV3Oracle()
	m.snapshot(t, s.completeSnapshot(t, c, s.snapshotPage(t, c, "")), 1, map[string]string{id: "APPLIED"})
	s.inject(t, c, "late", id, object{"lateness": iso(delay)})
	s.inject(t, c, "delete", id, nil)
	cut := s.completeSnapshot(t, c, s.snapshotPage(t, c, ""))
	m.snapshot(t, cut, 2, map[string]string{id: "RETIRED"})
	retired := m.state(c.Epoch, id)
	s.advance(t, iso(delay))

	last := cut[len(cut)-1]
	pull := func(afterRevision int64, outcome string) v3Item {
		t.Helper()
		if last.Resume.Cursor != "" {
			p := s.cursorPage(t, c, last.Resume.Cursor)
			it := onlyV3Item(t, p, id, 0, "UPSERT")
			v3Require(t, it.Revision > afterRevision, "delta revision did not advance")
			m.observe(t, p, it, "EVENT", 0, outcome)
			last.Resume.Cursor = v3Token(t, p.Next)
			return it
		}
		q := v3Query("WATERMARK", "cursor", "")
		q.Set("changedSince", last.Resume.Watermark["changedSince"])
		for range 10 {
			p := s.page(t, c, "WATERMARK", q)
			for _, it := range p.Items {
				v3Require(t, it.Op != "DELETE", "snapshot-only delete leaked into the delta")
				if it.ID == id && it.Revision > afterRevision {
					m.observe(t, p, it, "EVENT", 0, outcome)
					return it
				}
			}
			if !p.HasMore {
				break
			}
			q = v3Query("WATERMARK", "cursor", v3Token(t, p.Next))
		}
		t.Fatalf("resume did not cover %s after revision %d", id, afterRevision)
		return v3Item{}
	}
	old := pull(retired.revision, "SUPERSEDED")
	oldAt, _ := time.Parse(time.RFC3339Nano, old.ChangedAt)
	v3Require(t, !oldAt.After(retired.absenceAt) && m.state(c.Epoch, id) == retired, "a pre-cut update resurrected the object")
	s.inject(t, c, "create", id, nil)
	fresh := pull(old.Revision, "REACTIVATED")
	freshAt, _ := time.Parse(time.RFC3339Nano, fresh.ChangedAt)
	v3Require(t, freshAt.After(retired.absenceAt) && m.state(c.Epoch, id).binding == retired.binding,
		"post-cut update failed to reactivate the historical binding")
}

func (s v3Suite) bootstrapTombstone(t *testing.T, c v3Collection) {
	const id = "v3-bootstrap-tombstone"
	s.inject(t, c, "create", id, nil)
	delay := v3Delay(t, c)
	if delay > 0 {
		s.inject(t, c, "late", id, object{"lateness": iso(delay)})
	}
	s.inject(t, c, "delete", id, nil)
	v3Require(t, c.Deletions == "EXPLICIT", "invalid bootstrap fixture")
	p := s.snapshotPage(t, c, "")
	deleted := onlyV3Item(t, p, id, 0, "DELETE")
	m := newV3Oracle()
	m.snapshot(t, []v3Page{p}, 1, map[string]string{id: "RETIRED"}) // R14, SNAPSHOT_DELETE
	tombstone := m.state(c.Epoch, id)
	v3Require(t, tombstone.binding == 0 && tombstone.retiredBy == "SNAPSHOT_DELETE", "first tombstone allocated a binding")
	cursor := p.Resume.Cursor
	if delay > 0 {
		s.advance(t, iso(delay))
		late := s.cursorPage(t, c, cursor)
		it := onlyV3Item(t, late, id, 0, "UPSERT")
		m.observe(t, late, it, "EVENT", 0, "SUPERSEDED") // I5 at bootstrap
		v3Require(t, m.state(c.Epoch, id) == tombstone, "bootstrap lost its tombstone")
		cursor = v3Token(t, late.Next)
	}
	s.inject(t, c, "duplicate", id, object{"revision": deleted.Revision})
	repeat := s.cursorPage(t, c, cursor)
	it := onlyV3Item(t, repeat, id, deleted.Revision, "DELETE")
	m.observe(t, repeat, it, "EVENT", 0, "DUPLICATE") // R13, equal revision in a different observation kind
	v3Require(t, it.hash() == deleted.hash() && len(m.effects) == 1 && m.state(c.Epoch, id) == tombstone,
		"equal tombstone produced a second retirement")
}

func (s v3Suite) deltaTombstone(t *testing.T, c v3Collection) {
	const id = "v3-unknown"
	cursor := v3Token(t, s.cursorPage(t, c, "").Next)
	s.inject(t, c, "tombstone", id, nil)
	p := s.cursorPage(t, c, cursor)
	m := newV3Oracle()
	deleted := onlyV3Item(t, p, id, 0, "DELETE")
	m.observe(t, p, deleted, "EVENT", 0, "RETIRED") // R14, EVENT
	v3Require(t, m.state(c.Epoch, id).binding == 0, "first EVENT tombstone allocated a binding")
	s.inject(t, c, "create", id, nil)
	p = s.cursorPage(t, c, v3Token(t, p.Next))
	created := onlyV3Item(t, p, id, 0, "UPSERT")
	v3Require(t, created.Revision > deleted.Revision, "first live revision did not advance past the tombstone")
	m.observe(t, p, created, "EVENT", 0, "APPLIED")
	v3Require(t, m.state(c.Epoch, id).binding != 0 && len(m.effects) == 2, "first live revision did not resolve the binding")
}

func (s v3Suite) rowProvenance(t *testing.T, c v3Collection) {
	const id = "v3-provenance"
	s.do(t, "provenance", c.Collection, nil)
	cursor := v3Token(t, s.cursorPage(t, c, "").Next)
	makeURL := func(path string) string {
		u := url.URL{Scheme: "https", Host: id + ".invalid", Path: path}
		return u.String()
	}
	originalURL, correctedURL, discordantURL := makeURL("/original"), makeURL("/corrected"), makeURL("/discordant")
	s.inject(t, c, "create", id, object{"properties": map[string]string{"SOURCE_URL": originalURL, "CONSULTED_ON": "2026-11-24"}})
	m := newV3Oracle()
	pull := func(rev int64, wantURL, outcome string, advance bool) v3Item {
		t.Helper()
		p := s.cursorPage(t, c, cursor)
		it := onlyV3Item(t, p, id, rev, "UPSERT")
		v3Require(t, v3JSON[string](t, it.Properties["SOURCE_URL"]) == wantURL &&
			v3JSON[string](t, it.Properties["CONSULTED_ON"]) == "2026-11-24", "ROW provenance was changed in transport")
		m.observe(t, p, it, "EVENT", 0, outcome)
		if advance {
			cursor = v3Token(t, p.Next)
		}
		return it
	}
	original := pull(0, originalURL, "APPLIED", true)
	before := m.state(c.Epoch, id)
	s.inject(t, c, "duplicate", id, nil)
	pull(original.Revision, originalURL, "DUPLICATE", true)
	v3Require(t, m.state(c.Epoch, id) == before && len(m.effects) == 1, "provenance replay changed the state")
	s.inject(t, c, "update", id, object{"properties": map[string]string{"SOURCE_URL": correctedURL}})
	corrected := pull(0, correctedURL, "APPLIED", true)
	v3Require(t, corrected.Revision > original.Revision, "URL correction did not advance the revision")
	v3Require(t, bytesEqualV3Properties(original, corrected, "SOURCE_URL"), "URL-only correction changed other ROW properties")
	current := m.state(c.Epoch, id)
	v3Require(t, current.binding == before.binding && current.hash == corrected.hash() && m.effects[0].hash == original.hash(),
		"URL correction lost binding or prior evidence")
	s.inject(t, c, "duplicate", id, nil)
	pull(corrected.Revision, correctedURL, "DUPLICATE", true)
	s.inject(t, c, "conflict", id, object{"revision": corrected.Revision, "properties": map[string]string{"SOURCE_URL": discordantURL}})
	otherURL := makeURL("/other-discordant")
	s.inject(t, c, "conflict", id, object{"revision": corrected.Revision, "properties": map[string]string{"SOURCE_URL": otherURL}})
	discordant := pull(corrected.Revision, discordantURL, "CONFLICT", false)
	firstConflict := s.cursorPage(t, c, cursor)
	v3Require(t, firstConflict.HasMore, "first conflict hid the second arrival")
	secondConflict := s.cursorPage(t, c, v3Token(t, firstConflict.Next))
	other := onlyV3Item(t, secondConflict, id, corrected.Revision, "UPSERT")
	m.observe(t, secondConflict, other, "EVENT", 0, "CONFLICT")
	v3Require(t, v3JSON[string](t, other.Properties["SOURCE_URL"]) == otherURL && other.hash() != discordant.hash() &&
		m.occurrences[len(m.occurrences)-2].proof == m.occurrences[len(m.occurrences)-1].proof,
		"distinct discordant arrivals did not preserve both fingerprints on the same key")
	v3Require(t, bytesEqualV3Properties(corrected, discordant, "SOURCE_URL") && corrected.ChangedAt == discordant.ChangedAt &&
		corrected.hash() != discordant.hash() && m.state(c.Epoch, id) == current && len(m.effects) == 2,
		"URL-only conflict or replay changed the original effect")
}

func bytesEqualV3Properties(a, b v3Item, except string) bool {
	a.Properties, b.Properties = maps.Clone(a.Properties), maps.Clone(b.Properties)
	delete(a.Properties, except)
	delete(b.Properties, except)
	return digest(a.Properties) == digest(b.Properties)
}

func (s v3Suite) failure(t *testing.T, c v3Collection, cursor, reason, newEpoch string) {
	t.Helper()
	status, body := s.request(t, http.MethodGet, v3Path(c.Collection, "items"), s.bearer, v3Query("CURSOR", "cursor", cursor), nil)
	v3Require(t, status == http.StatusGone, "wanted HTTP 410 %s, got %d", reason, status)
	failure := v3JSON[struct{ Code, SourceCode, Reason, Epoch, SchemaVersion string }](t, body)
	expired := failure.Code == "SOURCE_CURSOR_EXPIRED" || (failure.Code == "CURSOR_EXPIRED" && failure.SourceCode == "SOURCE_CURSOR_EXPIRED")
	v3Require(t, expired && failure.Reason == reason && failure.SchemaVersion != "",
		"wanted SOURCE_CURSOR_EXPIRED/%s, got %s/%s", reason, failure.Code, failure.Reason)
	if newEpoch != "" {
		v3Require(t, failure.Epoch == newEpoch, "epoch error did not report the new epoch")
	}
}

func (s v3Suite) retentionAndEpoch(t *testing.T, c v3Collection) {
	const id = "v3-epoch"
	start := v3Token(t, s.cursorPage(t, c, "").Next)
	s.inject(t, c, "create", id, nil)
	initial := s.cursorPage(t, c, start)
	original := onlyV3Item(t, initial, id, 0, "UPSERT")
	m := newV3Oracle()
	m.observe(t, initial, original, "EVENT", 0, "APPLIED")
	s.inject(t, c, "update", id, nil)
	keep, err := duration(c.Retention)
	v3Require(t, err == nil && keep < time.Duration(math.MaxInt64)-time.Second, "retention cannot be advanced safely")
	s.advance(t, iso(keep+time.Second))
	s.failure(t, c, v3Token(t, initial.Next), "RETENTION", "")
	v3Require(t, s.collection(t, c.Collection).Epoch == c.Epoch, "retention changed the epoch")

	readable := v3Token(t, s.cursorPage(t, c, "").Next)
	s.do(t, "reset", c.Collection, nil)
	next := s.collection(t, c.Collection)
	v3Require(t, next.Epoch != c.Epoch, "reset reused the epoch")
	s.failure(t, c, readable, "EPOCH_CHANGED", next.Epoch)
	s.inject(t, next, "create", id, nil)
	after := s.cursorPage(t, next, "")
	recreated := onlyV3Item(t, after, id, 0, "UPSERT")
	if s.exactRevisions {
		v3Require(t, recreated.Revision == original.Revision, "mock reset did not reuse the original revision")
	}
	m.observe(t, after, recreated, "EVENT", 0, "APPLIED")
	oldKey := v3Key{epoch: c.Epoch, kind: "EVENT", id: id, revision: original.Revision}
	newKey := v3Key{epoch: next.Epoch, kind: "EVENT", id: id, revision: recreated.Revision}
	v3Require(t, oldKey != newKey && oldKey.handoff(c.Collection, "bundle") != newKey.handoff(c.Collection, "bundle") &&
		len(m.effects) == 2 && m.state(c.Epoch, id).binding != m.state(next.Epoch, id).binding, "new epoch shared the old observation")
}

func (s v3Suite) watermarkRules(t *testing.T, c v3Collection) {
	const id = "v3-watermark"
	s.inject(t, c, "create", id, nil)
	initial := s.watermarkPage(t, c, "")
	original := onlyV3Item(t, initial, id, 0, "UPSERT")
	delay := v3Delay(t, c)
	if delay > 0 {
		s.inject(t, c, "late", id, object{"lateness": iso(delay)})
	}
	s.inject(t, c, "duplicate", id, nil)
	q := v3Query("WATERMARK", "cursor", "")
	q.Set("changedSince", original.ChangedAt)
	first := s.page(t, c, "WATERMARK", q)
	onlyV3Item(t, first, id, original.Revision, "UPSERT") // Inclusive first bound.
	v3Require(t, first.HasMore, "duplicate did not receive a separate arrival")
	token := v3Token(t, first.Next)
	second := s.watermarkPage(t, c, token)
	replayed := onlyV3Item(t, second, id, original.Revision, "UPSERT")
	v3Require(t, replayed.hash() == original.hash() && !second.HasMore, "duplicate changed the item or exposed a premature late event")
	if delay > 0 {
		s.advance(t, iso(delay))
	} else {
		s.inject(t, c, "update", id, nil)
	}
	sameV3Replay(t, second, s.watermarkPage(t, c, token))
	q.Set("afterId", id)
	last := s.page(t, c, "WATERMARK", q)
	late := onlyV3Item(t, last, id, 0, "UPSERT")
	changedAt, _ := time.Parse(time.RFC3339Nano, late.ChangedAt)
	originalAt, _ := time.Parse(time.RFC3339Nano, original.ChangedAt)
	v3Require(t, late.Revision > original.Revision && changedAt.After(originalAt) && !last.HasMore, "revision and changedAt do not increase together")
}
