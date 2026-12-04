package main

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func (l *lab) projectedPage(path string, excluded ...string) envelope {
	l.Helper()
	w := l.request("GET", path, "", "reader", 200)
	for _, text := range excluded {
		if strings.Contains(w.Body.String(), text) {
			l.Fatalf("excluded %q appears in the response: %s", text, w.Body.String())
		}
	}
	return decode[envelope](l.T, w)
}

func checkProjectedItems(t *testing.T, page envelope, fields string, items ...item) {
	t.Helper()
	if len(page.Items) != len(items) {
		t.Fatalf("expected %d items, got %+v", len(items), page.Items)
	}
	for i, want := range items {
		if want.Op == "UPSERT" {
			props := map[string]any{}
			for _, name := range strings.Split(fields, ",") {
				props[name] = want.Properties[name]
			}
			want.Properties = props
		}
		if !reflect.DeepEqual(page.Items[i], want) {
			t.Fatalf("expected %+v, got %+v", want, page.Items[i])
		}
	}
}

func (l *lab) projectionError(path, code string) {
	l.Helper()
	w := l.request("GET", path, "", "reader", 400)
	b := decode[struct{ Code, Epoch string }](l.T, w)
	if b.Code != code || b.Epoch != l.Epoch || strings.Contains(w.Body.String(), "SCONOSCIUTO") {
		l.Fatalf("expected %s without field names, got %s", code, w.Body.String())
	}
}

func TestProjectionSnapshotAndCursor(t *testing.T) {
	l := newLab(t)
	const fields = "cap,indirizzo"
	a := l.inject("edicole", "create", "A").Rows[0].Item
	phone, _ := a.Properties["telefono"].(string)
	b := l.inject("edicole", "create", "B").Rows[0].Item
	l.inject("edicole", "create", "C")
	c := l.inject("edicole", "delete", "C").Rows[0].Item
	path := itemsURL + "?mode=SNAPSHOT&limit=2"
	full := l.page(path)
	if !reflect.DeepEqual(full.Items, []item{a, b}) || phone == "" || a.Properties["id"] != a.ID {
		t.Fatalf("unexpected full snapshot: %+v", full.Items)
	}
	first := l.projectedPage(path+"&fields=indirizzo,cap,cap", `"telefono"`, phone, `"geometria"`)
	checkProjectedItems(t, first, fields, a, b)
	if first.Next == nil || !first.HasMore || *first.SnapshotID == *full.SnapshotID || first.Version != full.Version || first.FieldsSha256 != full.FieldsSha256 {
		t.Fatalf("unexpected projected snapshot metadata: %+v", first)
	}
	l.projectionError(path+"&page="+*full.Next+"&fields="+fields, "INVALID_POSITION")
	page := itemsURL + "?mode=SNAPSHOT&page=" + *first.Next
	l.projectionError(page+"&fields=cap", "INVALID_POSITION")
	l.restart()
	last := l.projectedPage(page, `"properties"`, `"telefono"`, phone)
	checkProjectedItems(t, last, fields, c)
	if last.Resume == nil || last.Resume.Cursor == "" || last.Resume.Watermark["fields"] != fields || *last.SnapshotID != *first.SnapshotID ||
		!reflect.DeepEqual(last, l.page(page+"&fields="+fields)) {
		t.Fatalf("projection was not preserved on snapshot continuation: %+v", last)
	}
	updated := l.inject("edicole", "update", "A").Rows[0].Item
	deleted := l.inject("edicole", "delete", "B").Rows[0].Item
	poll := itemsURL + "?cursor=" + last.Resume.Cursor
	l.projectionError(poll+"&fields=telefono", "INVALID_POSITION")
	delta := l.projectedPage(poll+"&limit=1", `"telefono"`, phone, `"geometria"`)
	checkProjectedItems(t, delta, fields, updated)
	if delta.Next == nil || !delta.HasMore {
		t.Fatalf("expected more delta items: %+v", delta)
	}
	page = itemsURL + "?cursor=" + *delta.Next
	l.projectionError(page+"&fields=telefono", "INVALID_POSITION")
	end := l.projectedPage(page, `"properties"`, `"telefono"`, phone)
	checkProjectedItems(t, end, fields, deleted)
	if end.Next == nil || end.HasMore {
		t.Fatalf("expected the next poll position: %+v", end)
	}
	updated = l.inject("edicole", "update", "A").Rows[0].Item
	checkProjectedItems(t, l.projectedPage(itemsURL+"?cursor="+*end.Next, `"telefono"`, phone), fields, updated)
}

func TestProjectionWatermarkAndRelativeField(t *testing.T) {
	l := newLab(t)
	const base = "/collections/cantieri/items"
	const fields = "data_fine"
	a := l.inject("cantieri", "create", "A").Rows[0].Item
	b := l.inject("cantieri", "create", "B").Rows[0].Item
	snapshot := l.projectedPage(base+"?fields="+fields, `"data_inizio"`, `"geometria"`)
	checkProjectedItems(t, snapshot, fields, a, b)
	q := url.Values{"mode": {"WATERMARK"}, "limit": {"1"}}
	for k, v := range snapshot.Resume.Watermark {
		q.Set(k, v)
	}
	first := l.projectedPage(base+"?"+q.Encode(), `"data_inizio"`, `"geometria"`)
	checkProjectedItems(t, first, fields, a)
	if first.Next == nil || !first.HasMore {
		t.Fatalf("expected a watermark continuation: %+v", first)
	}
	page := base + "?mode=WATERMARK&cursor=" + *first.Next
	l.projectionError(page+"&fields=data_inizio", "INVALID_POSITION")
	last := l.projectedPage(page, `"data_inizio"`, `"geometria"`)
	checkProjectedItems(t, last, fields, b)
	if last.Next != nil || last.HasMore {
		t.Fatalf("expected the last watermark page: %+v", last)
	}
}

func TestProjectionValidationAgainstCurrentSchema(t *testing.T) {
	l := newLab(t)
	for _, value := range []string{"SCONOSCIUTO", "data_fine", "Cap", "", "cap,", "cap,+indirizzo"} {
		l.projectionError(itemsURL+"?fields="+value, "INVALID_FIELDS")
	}
	l.projectionError(itemsURL+"?fields=cap&fields=indirizzo", "INVALID_POSITION")
	l.projectionError(itemsURL+"?fields=%ZZ", "INVALID_POSITION")
	first := l.page(itemsURL + "?fields=telefono")
	l.command("schema", `{"collection":"edicole","action":"rename","name":"telefono","newName":"recapito"}`)
	l.projectionError(itemsURL+"?cursor="+*first.Next, "INVALID_FIELDS")
	l.projectionError(itemsURL+"?fields=telefono", "INVALID_FIELDS")
	want := l.inject("edicole", "create", "A").Rows[0].Item
	checkProjectedItems(t, l.projectedPage(itemsURL+"?fields=recapito,id", `"telefono"`), "recapito,id", want)
}

func TestSUAPProjectionWithStatusFilter(t *testing.T) {
	l := newSUAPLab(t)
	const fields = "data_chiusura_scia"
	const id = "SCIA-FITT-A"
	l.inject("scia_vicinato", "create", id)
	closed := l.inject("scia_vicinato", "close", id).Rows[0].Item
	snapshot := l.projectedPage(suapItems+"?mode=SNAPSHOT&status=EVASA&fields="+fields, `"stato_pratica"`, "EVASA", `"cf_impresa"`)
	checkProjectedItems(t, snapshot, fields, closed)
	reopened := l.inject("scia_vicinato", "reopen", id).Rows[0].Item
	delta := l.projectedPage(suapItems+"?cursor="+snapshot.Resume.Cursor, `"stato_pratica"`, "RIESAME", `"cf_impresa"`)
	checkProjectedItems(t, delta, fields, reopened)
}
