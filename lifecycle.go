package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// A domain supplies its native field names and codes for the three lifecycle roles.
type lifecycle struct {
	StateField     string `json:"stateField"`
	PresentedField string `json:"presentedField"`
	ClosedField    string `json:"closedField"`
	Initial        string `json:"initial"`
	Closed         string `json:"closed"`
	Reopened       string `json:"reopened"`
}

func (l *lifecycle) states() []string {
	return []string{l.Initial, l.Closed, l.Reopened}
}

func (s schema) validateLifecycle() error {
	managed := map[string]bool{}
	if l := s.Lifecycle; l != nil {
		seen := map[string]bool{}
		for _, state := range l.states() {
			if strings.TrimSpace(state) != state || state == "" || strings.Contains(state, ",") || seen[state] {
				return fmt.Errorf("lifecycle requires three distinct state codes without commas")
			}
			seen[state] = true
		}
		for _, spec := range []struct {
			name, kind string
			nullable   bool
		}{{l.StateField, "string", false}, {l.PresentedField, "date", false}, {l.ClosedField, "date", true}} {
			i := slices.IndexFunc(s.Fields, func(f field) bool { return f.Name == spec.name })
			if i < 0 || spec.name == "id" || managed[spec.name] || s.Generators[spec.name].Kind != "lifecycle" ||
				s.Fields[i].Type != spec.kind || s.Fields[i].Nullable != spec.nullable {
				return fmt.Errorf("invalid lifecycle field %q", spec.name)
			}
			managed[spec.name] = true
		}
	}
	for name, g := range s.Generators {
		if g.Kind == "lifecycle" && !managed[name] {
			return fmt.Errorf("fields.%s: lifecycle generator requires a lifecycle field", name)
		}
	}
	return nil
}

func (l *lifecycle) describe(out object) object {
	if l != nil {
		out["stateField"], out["states"] = l.StateField, l.states()
	}
	return out
}

func (l *lifecycle) initialize(e *record) {
	e.Status, e.PresentedOn, e.ClosedOn = l.Initial, e.ChangedAt.Format(time.DateOnly), ""
}

// Keep the previous state on change events so filtered delta readers also
// receive exits. Updates, including delayed ones, preserve the native dates.
func (l *lifecycle) apply(e *record, prev record, kind string) error {
	e.Status, e.PreviousStatus = prev.Status, prev.Status
	e.PresentedOn, e.ClosedOn = prev.PresentedOn, prev.ClosedOn
	switch kind {
	case "create":
		l.initialize(e)
	case "close":
		if prev.Status != l.Initial && prev.Status != l.Reopened {
			return fmt.Errorf("closing requires an open record")
		}
		e.Status, e.ClosedOn = l.Closed, e.ChangedAt.Format(time.DateOnly)
	case "reopen":
		if prev.Status != l.Closed {
			return fmt.Errorf("reopening requires a closed record")
		}
		e.Status, e.ClosedOn = l.Reopened, ""
	}
	return nil
}

func (l *lifecycle) value(name string, r record) any {
	switch name {
	case l.StateField:
		return r.Status
	case l.PresentedField:
		return r.PresentedOn
	default:
		if r.ClosedOn == "" {
			return nil
		}
		return r.ClosedOn
	}
}
