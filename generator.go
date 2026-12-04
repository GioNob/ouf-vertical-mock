package main

import (
	"context"
	"fmt"
	"log"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
)

type injection struct {
	Collection string            `json:"collection"`
	Kind       string            `json:"kind"`
	ID         string            `json:"id"`
	Count      int               `json:"count"`
	Lateness   string            `json:"lateness"`
	Revision   *int64            `json:"revision"`
	Properties map[string]string `json:"properties"`
	overrides  map[string]fixtureValue
}

// Laboratory provenance is inert text. Parse it locally to validate its shape.
func provenanceOverrides(sc schema, values map[string]string) (map[string]fixtureValue, bool) {
	if len(values) == 0 {
		return nil, true
	}
	out := make(map[string]fixtureValue, len(values))
	for name, value := range values {
		var kind string
		switch name {
		case "SOURCE_URL":
			u, err := url.Parse(value)
			if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return nil, false
			}
			kind = "string"
		case "CONSULTED_ON":
			if _, err := time.Parse(time.DateOnly, value); err != nil {
				return nil, false
			}
			kind = "date"
		default:
			return nil, false
		}
		if sc.Generators[name].Kind == "lifecycle" ||
			!slices.ContainsFunc(sc.Fields, func(f field) bool { return f.Name == name && f.Type == kind }) {
			return nil, false
		}
		out[name] = fixtureValue{Type: kind, Value: value}
	}
	return out, true
}

// Stable initial order and constant-time insert/remove keep a large batch
// deterministic without sorting the full collection for every operation.
type targets struct {
	ids   []string
	index map[string]int
}

func newTargets() *targets {
	return &targets{index: map[string]int{}}
}

func (t *targets) add(id string) {
	if _, exists := t.index[id]; !exists {
		t.index[id] = len(t.ids)
		t.ids = append(t.ids, id)
	}
}

func (t *targets) remove(id string) {
	i, ok := t.index[id]
	if !ok {
		return
	}
	last := len(t.ids) - 1
	t.ids[i] = t.ids[last]
	t.index[t.ids[i]] = i
	t.ids = t.ids[:last]
	delete(t.index, id)
}

func (t *targets) choose(id string, draw uint64) (string, bool) {
	if id != "" {
		_, ok := t.index[id]
		return id, ok
	}
	if len(t.ids) == 0 {
		return "", false
	}
	return t.ids[draw%uint64(len(t.ids))], true
}

// Plan against private indexes. A failed target leaves the entire command
// (including sequence allocation and the deterministic sampler) untouched.
func (s *store) plan(tx *transaction, in injection, now time.Time) error {
	c := s.Collections[in.Collection]
	lifecycle := c.Definition.Lifecycle
	retired := s.RetiredIDs[in.Collection]
	visible := maps.Clone(c.live)
	latest := maps.Clone(visible)
	for _, p := range s.Pending {
		if p.Collection == in.Collection {
			indexEvent(latest, p)
		}
	}
	limit, _ := duration(c.Rate.MaxLateness)
	live, recent := newTargets(), newTargets()
	for _, id := range slices.Sorted(maps.Keys(latest)) {
		if latest[id].Op != "DELETE" {
			live.add(id)
		}
		if e, ok := visible[id]; ok && now.Sub(e.ChangedAt) <= limit {
			recent.add(id)
		}
	}
	arrive := func(e record) {
		e.RecordedAt = now
		if len(tx.Events) > 0 && tx.Events[len(tx.Events)-1].RecordedAt.After(e.RecordedAt) {
			e.RecordedAt = tx.Events[len(tx.Events)-1].RecordedAt
		}
		if e.ChangedAt.After(e.RecordedAt) {
			e.RecordedAt = e.ChangedAt
		}
		e.Seq = s.head() + int64(len(tx.Events)) + 1
		tx.Events = append(tx.Events, e)
		indexEvent(visible, e)
		if now.Sub(visible[e.ID].ChangedAt) <= limit {
			recent.add(e.ID)
		}
	}
	for range in.Count {
		tx.Operations++
		n := s.Operations + int64(tx.Operations)
		draw := func(i int) uint64 { return sample(s.Seed, in.Collection, "", "operation", n, i) }
		kind, origin := in.Kind, "INJECTED"
		if kind == "" {
			origin = "GENERATED"
			choice := int(draw(2) % 100)
			switch {
			case len(live.ids) == 0:
				kind = "create"
			case int(draw(3)%100) < c.Rate.Late:
				kind = "late"
			case choice < c.Rate.Create:
				kind = "create"
			case choice < c.Rate.Create+c.Rate.Update:
				kind = "update"
			default:
				kind = "delete"
			}
		}
		duplicate := func(id string) bool {
			target, ok := recent.choose(id, draw(1))
			if !ok {
				return false
			}
			e := visible[target]
			e.Kind, e.Origin, e.Lateness, e.Version = "DUPLICATE", origin, "", c.Active
			arrive(e)
			return true
		}
		if kind == "duplicate" {
			if in.Revision != nil {
				e, ok := s.recentRevision(in.Collection, in.ID, *in.Revision, now, limit)
				if !ok {
					return fmt.Errorf("no retained revision within maxLateness")
				}
				e.Kind, e.Origin, e.Lateness, e.Version = "DUPLICATE", origin, "", c.Active
				// Preserve an active snapshot mask when replaying its revision.
				e.SnapshotHidden = visible[e.ID].Revision == e.Revision && visible[e.ID].SnapshotHidden
				arrive(e)
			} else if !duplicate(in.ID) {
				return fmt.Errorf("no visible target within maxLateness")
			}
			continue
		}
		if kind == "conflict" || kind == "hide" || kind == "show" {
			e, err := s.fixtureRecord(c, visible[in.ID], in, now, limit)
			if err != nil {
				return err
			}
			arrive(e)
			continue
		}
		e := record{Collection: in.Collection, Version: c.Active, Origin: origin, Kind: strings.ToUpper(kind),
			ChangedAt: now, ID: in.ID, Op: "UPSERT"}
		switch kind {
		case "create":
			if e.ID == "" {
				base := fmt.Sprintf("%s%06d", c.Definition.Prefix, n)
				e.ID = base
				for suffix := 1; latest[e.ID].ID != "" || retired[e.ID]; suffix++ {
					e.ID = fmt.Sprintf("%s-%d", base, suffix)
				}
			}
			if prev, ok := latest[e.ID]; ok && prev.Op != "DELETE" {
				return fmt.Errorf("target already exists")
			}
			if retired[e.ID] || (lifecycle != nil && latest[e.ID].ID != "") {
				return fmt.Errorf("target identifier has already been used")
			}
		case "tombstone":
			if c.Definition.Delta.Deletions != "EXPLICIT" || (latest[e.ID].ID != "" && latest[e.ID].Op != "DELETE") {
				return fmt.Errorf("tombstone requires an unknown or deleted target in an explicit deletion collection")
			}
		default:
			target, ok := live.choose(in.ID, draw(1))
			if !ok {
				return fmt.Errorf("no live target")
			}
			e.ID = target
		}
		prev := latest[e.ID]
		if in.Revision != nil {
			if *in.Revision <= prev.Revision {
				return fmt.Errorf("revision must advance")
			}
			e.Revision = *in.Revision
		} else {
			if prev.Revision == math.MaxInt64 {
				if origin == "GENERATED" {
					continue
				}
				return fmt.Errorf("revision exhausted")
			}
			e.Revision = prev.Revision + 1
		}
		if !e.ChangedAt.After(prev.ChangedAt) {
			e.ChangedAt = prev.ChangedAt.Add(time.Nanosecond)
		}
		if lifecycle != nil {
			if origin == "GENERATED" && kind == "update" && draw(6)%3 == 0 {
				kind = "close"
				if prev.Status == lifecycle.Closed {
					kind = "reopen"
				}
				e.Kind = strings.ToUpper(kind)
			}
			if err := lifecycle.apply(&e, prev, kind); err != nil {
				return err
			}
		}
		if kind == "delete" || kind == "tombstone" {
			e.Op = "DELETE"
			live.remove(e.ID)
		} else {
			e.Properties = applyOverrides(prev.Properties, in.overrides)
			live.add(e.ID)
		}
		indexEvent(latest, e)
		if kind == "late" {
			delay, _ := duration(in.Lateness)
			if delay == 0 {
				delay = time.Second * time.Duration(1+draw(4)%uint64(limit/time.Second))
			}
			e.Kind, e.Due, e.Lateness = "LATE_UPDATE", e.ChangedAt.Add(delay), iso(delay)
			tx.Pending = append(tx.Pending, e)
		} else {
			arrive(e)
		}
		if origin == "GENERATED" && int(draw(5)%100) < c.Rate.Duplicate {
			duplicate("")
		}
	}
	return nil
}

func applyOverrides(original, overrides map[string]fixtureValue) map[string]fixtureValue {
	if len(overrides) == 0 {
		return original
	}
	merged := make(map[string]fixtureValue, len(original)+len(overrides))
	maps.Copy(merged, original)
	maps.Copy(merged, overrides)
	return merged
}

func (s *store) recentRevision(collection, id string, revision int64, now time.Time, limit time.Duration) (record, bool) {
	for _, e := range slices.Backward(s.history) {
		if e.Collection != collection || e.ID != id || e.Revision != revision || now.Sub(e.ChangedAt) > limit {
			continue
		}
		switch e.Kind {
		case "CONFLICT", "SNAPSHOT_HIDE", "SNAPSHOT_SHOW":
			continue
		}
		return e, true
	}
	return record{}, false
}

func (s *store) fixtureRecord(c *collection, e record, in injection, now time.Time, limit time.Duration) (record, error) {
	if in.Kind == "conflict" {
		if in.Revision != nil {
			e, _ = s.recentRevision(in.Collection, in.ID, *in.Revision, now, limit)
		}
		if e.ID == "" || now.Sub(e.ChangedAt) > limit || !c.offersEvent(e) {
			return record{}, fmt.Errorf("no visible target within maxLateness")
		}
		original := render(s.Seed, e, c.Versions[c.Active])
		if len(in.overrides) != 0 {
			e.Properties = applyOverrides(e.Properties, in.overrides)
		} else if e.Op == "UPSERT" && c.Definition.Delta.Deletions == "EXPLICIT" {
			e.Op = "DELETE"
		} else {
			e.Op = "UPSERT"
			// An unknown tombstone has no lifecycle values to carry into the copy.
			if lifecycle := c.Definition.Lifecycle; lifecycle != nil && e.Status == "" {
				lifecycle.initialize(&e)
			}
		}
		if itemHash(original) == itemHash(render(s.Seed, e, c.Versions[c.Active])) {
			return record{}, fmt.Errorf("conflict must change the rendered item")
		}
		e.Kind = "CONFLICT"
	} else {
		hide := in.Kind == "hide"
		if c.Definition.Delta.Deletions != "SNAPSHOT_ABSENCE" || e.Op != "UPSERT" || e.SnapshotHidden == hide {
			return record{}, fmt.Errorf("snapshot visibility target unavailable")
		}
		e.Kind, e.SnapshotHidden = "SNAPSHOT_"+strings.ToUpper(in.Kind), hide
	}
	e.Origin, e.Version, e.Lateness = "INJECTED", c.Active, ""
	return e, nil
}

func (s *store) cycle() error {
	s.at = s.clock().UTC()
	defer func() { s.at = time.Time{} }()
	if err := s.maintain(); err != nil {
		return err
	}
	var tx transaction
	for _, name := range slices.Sorted(maps.Keys(s.Collections)) {
		if err := s.plan(&tx, injection{Collection: name, Count: s.Collections[name].Rate.Count}, s.now()); err != nil {
			return err
		}
	}
	if tx.Operations == 0 {
		return nil
	}
	return s.commit(tx)
}

func (s *store) schedule(ctx context.Context) {
	for {
		s.Lock()
		interval := s.Cycle
		s.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.reschedule:
			timer.Stop()
		case <-timer.C:
			s.Lock()
			err := s.cycle()
			s.Unlock()
			if err != nil {
				log.Printf("generation: %v", err)
			}
		}
	}
}
