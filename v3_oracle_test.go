package main

import (
	"strconv"
	"testing"
	"time"
)

type v3Key struct {
	epoch, kind, id      string
	revision, generation int64
}

func (k v3Key) handoff(collection, publication string) string {
	var generation any
	if k.kind != "EVENT" {
		generation = k.generation
	}
	return "api:" + digest([]any{"tenant", "source", collection, k.epoch, k.kind, k.id,
		strconv.FormatInt(k.revision, 10), generation, publication})
}

type v3State struct {
	revision, seen  int64
	binding         int
	retiredBy, hash string
	absenceAt       time.Time
}

type v3Proof struct {
	key    v3Key
	schema string
}

func (p v3Proof) identity() v3Proof {
	if p.key.kind == "ABSENCE" {
		p.key.revision = 0
	}
	return p
}

type v3Occurrence struct {
	proof   v3Proof
	hash    string
	outcome string
}

// This source-side test oracle models the contract's transitions for a single
// collection. Binding numbers represent UUID continuity in these fixtures.
type v3Oracle struct {
	objects     map[[2]string]v3State
	proofs      map[v3Proof]string
	renditions  map[v3Key]map[string]bool
	occurrences []v3Occurrence
	effects     []v3Occurrence
	bindings    int
	generation  int64
	pending     []v3Page
	started     int64
}

func newV3Oracle() *v3Oracle {
	return &v3Oracle{objects: map[[2]string]v3State{}, proofs: map[v3Proof]string{}, renditions: map[v3Key]map[string]bool{}}
}

func (m *v3Oracle) state(epoch, id string) v3State {
	return m.objects[[2]string{epoch, id}]
}

func (m *v3Oracle) observe(t *testing.T, p v3Page, it v3Item, kind string, generation int64, want string) {
	t.Helper()
	k := v3Key{epoch: p.Epoch, kind: kind, id: it.ID, revision: it.Revision, generation: generation}
	at, err := time.Parse(time.RFC3339Nano, it.ChangedAt)
	v3Require(t, err == nil, "invalid observation timestamp")
	got := m.apply(v3Proof{k, p.SchemaVersion}, it.hash(), it.Op == "DELETE", at)
	v3Require(t, got == want, "%s %s r%d arrived as %s, wanted %s", kind, it.ID, it.Revision, got, want)
}

func (m *v3Oracle) apply(p v3Proof, hash string, tombstone bool, at time.Time) string {
	k := p.key
	obj := [2]string{k.epoch, k.id}
	rev := v3Key{epoch: k.epoch, id: k.id, revision: k.revision}
	prev := m.objects[obj]
	outcome := ""
	if old, ok := m.proofs[p.identity()]; ok {
		if old == hash {
			outcome = "DUPLICATE"
		} else {
			outcome = "CONFLICT"
		}
	} else {
		m.proofs[p.identity()] = hash
		if k.kind != "ABSENCE" {
			known := m.renditions[rev]
			if known == nil {
				known = map[string]bool{}
				m.renditions[rev] = known
			} else if !known[p.schema] {
				outcome = "DUPLICATE_REPUBLISHED"
			}
			known[p.schema] = true
		}
	}
	if outcome == "" {
		next := prev
		switch {
		case k.kind == "ABSENCE":
			next.retiredBy, next.absenceAt, next.hash = "ABSENCE", at, ""
			outcome = "RETIRED"
		case k.revision < prev.revision:
			outcome = "SUPERSEDED"
		case tombstone && prev.retiredBy != "" && k.revision == prev.revision:
			outcome = "DUPLICATE"
		case tombstone && prev.retiredBy != "":
			next.revision, outcome = k.revision, "REVISION_ADVANCED"
		case tombstone:
			next.revision, next.retiredBy, next.hash = k.revision, k.kind, ""
			outcome = "RETIRED"
		case k.kind == "PRESENCE" && prev.retiredBy == "" && k.revision == prev.revision:
			next.seen, outcome = k.generation, "SEEN"
		case prev.retiredBy == "ABSENCE" && k.kind == "EVENT" && !at.After(prev.absenceAt):
			outcome = "SUPERSEDED"
		default:
			next.revision, next.retiredBy, next.hash, next.absenceAt = k.revision, "", hash, time.Time{}
			if k.kind == "PRESENCE" {
				next.seen = k.generation
			}
			switch {
			case next.binding == 0:
				m.bindings++
				next.binding, outcome = m.bindings, "APPLIED"
			case prev.retiredBy != "":
				outcome = "REACTIVATED"
			default:
				outcome = "APPLIED"
			}
		}
		m.objects[obj] = next
	}
	row := v3Occurrence{p, hash, outcome}
	m.occurrences = append(m.occurrences, row)
	switch outcome {
	case "APPLIED", "RETIRED", "REACTIVATED", "REVISION_ADVANCED":
		m.effects = append(m.effects, row)
	}
	return outcome
}

func (m *v3Oracle) snapshot(t *testing.T, pages []v3Page, generation int64, want map[string]string) {
	t.Helper()
	last := pages[len(pages)-1]
	v3Require(t, last.SnapshotComplete != nil && *last.SnapshotComplete && generation > m.generation,
		"cannot apply an incomplete or old snapshot")
	m.generation = generation
	seen := map[string]bool{}
	for _, p := range pages {
		for _, it := range p.Items {
			v3Require(t, !seen[it.ID], "snapshot returned %s twice", it.ID)
			seen[it.ID] = true
			kind := "PRESENCE"
			if it.Op == "DELETE" {
				kind = "SNAPSHOT_DELETE"
			}
			m.observe(t, p, it, kind, generation, want[it.ID])
		}
	}
	for id, outcome := range want {
		if seen[id] {
			continue
		}
		prev := m.state(last.Epoch, id)
		v3Require(t, prev.revision > 0 && prev.retiredBy == "" && outcome == "RETIRED",
			"snapshot unexpectedly omitted %s", id)
		k := v3Key{epoch: last.Epoch, kind: "ABSENCE", id: id, revision: prev.revision, generation: generation}
		got := m.apply(v3Proof{k, last.SchemaVersion}, "", true, last.SnapshotAt)
		v3Require(t, got == outcome, "absence of %s: got %s", id, got)
	}
}

func (m *v3Oracle) stageSnapshot(t *testing.T, p v3Page, generation int64, want map[string]string) string {
	t.Helper()
	if len(m.pending) == 0 {
		v3Require(t, generation > m.started, "snapshot generation was reused")
		m.started = generation
	} else {
		first := m.pending[0]
		if generation != m.started || p.Epoch != first.Epoch || *p.SnapshotID != *first.SnapshotID ||
			!p.SnapshotAt.Equal(first.SnapshotAt) || p.SchemaVersion != first.SchemaVersion || p.FieldsSha256 != first.FieldsSha256 {
			m.pending = nil
			return "ABORTED"
		}
	}
	m.pending = append(m.pending, p)
	if !*p.SnapshotComplete {
		return "WAITING"
	}
	m.snapshot(t, m.pending, generation, want)
	m.pending = nil
	return "COMPLETE"
}

func TestV3R11CompleteSnapshotWithOlderRevision(t *testing.T) {
	const epoch, id = "epoch", "v3-stale-presence"
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	page := func(snapshotID string, after time.Duration, items ...v3Item) v3Page {
		complete := true
		return v3Page{Epoch: epoch, SchemaVersion: "schema", SnapshotID: &snapshotID,
			SnapshotAt: at.Add(after), SnapshotComplete: &complete, Items: items}
	}
	old := v3Item{ID: id, Op: "UPSERT", Revision: 7, ChangedAt: at.Format(time.RFC3339Nano)}
	current := old
	current.Revision = 12
	current.ChangedAt = at.Add(time.Second).Format(time.RFC3339Nano)
	m := newV3Oracle()
	m.snapshot(t, []v3Page{page("active", time.Second, current)}, 1, map[string]string{id: "APPLIED"})
	m.snapshot(t, []v3Page{page("absent", 2*time.Second)}, 2, map[string]string{id: "RETIRED"})
	retired, effects := m.state(epoch, id), len(m.effects)

	stale := page("stale", 3*time.Second, old)
	got := m.stageSnapshot(t, stale, 3, map[string]string{id: "SUPERSEDED"})
	if got != "COMPLETE" || m.generation != 3 || retired.retiredBy != "ABSENCE" || retired.revision != current.Revision ||
		m.state(epoch, id) != retired || len(m.effects) != effects {
		t.Fatal("validated older presence changed the retired object or produced an effect")
	}
}
